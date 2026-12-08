package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
)

// Windows layout:
//
//	%ProgramFiles%\Pixora\VIGIL Edge\vigil-edge.exe     program
//	%ProgramData%\Pixora\VIGIL Edge\edge.json            settings (SYSTEM and Administrators only)
//	%ProgramData%\Pixora\VIGIL Edge\data, drivers, cert, logs
//
// It runs as SYSTEM from the "VIGIL Edge" scheduled task: at startup, and every 5 minutes
// as a watchdog (a second copy is never started while one runs).
const taskName = "VIGIL Edge"

type winPaths struct{ prog, exe, data, cfg string }

func paths() winPaths {
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	p := winPaths{prog: filepath.Join(pf, "Pixora", "VIGIL Edge"), data: filepath.Join(pd, "Pixora", "VIGIL Edge")}
	p.exe = filepath.Join(p.prog, "vigil-edge.exe")
	p.cfg = filepath.Join(p.data, "edge.json")
	return p
}

// The lab kit's older edge location (setup-lab.ps1). Its settings are imported automatically.
func labConfigPath() string {
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "Pixora", "Vigil", "edge", "edge.json")
}

func step(n int, s string) { fmt.Printf("\n[%d] %s\n", n, s) }

func sh(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func isAdmin() bool {
	_, err := sh("net", "session")
	return err == nil
}

func install(importPath string, openConsole bool) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("the installer is for Windows; on Linux run the edge with -config (see deploy/linux)")
	}
	if !isAdmin() {
		return fmt.Errorf("run as administrator (right-click VIGIL-Edge-Setup.cmd → Run as administrator)")
	}
	p := paths()
	self, _ := os.Executable()
	fmt.Printf("VIGIL Edge %s installer\n", version)

	step(1, "Stopping any running edge")
	sh("schtasks", "/End", "/TN", taskName)
	sh("taskkill", "/F", "/IM", "vigil-edge.exe", "/FI", fmt.Sprintf("PID ne %d", os.Getpid()))
	time.Sleep(time.Second)

	step(2, "Copying the program to "+p.prog)
	if err := os.MkdirAll(p.prog, 0o755); err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(self), filepath.Clean(p.exe)) {
		if err := copyFile(self, p.exe); err != nil {
			return fmt.Errorf("copy program: %w", err)
		}
	}

	step(3, "Preparing settings in "+p.data)
	for _, d := range []string{"data", "drivers", "cert", "logs"} {
		if err := os.MkdirAll(filepath.Join(p.data, d), 0o755); err != nil {
			return err
		}
	}
	// Settings hold secrets: only SYSTEM (S-1-5-18) and Administrators (S-1-5-32-544).
	if out, err := sh("icacls", p.data, "/inheritance:r", "/grant:r", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F"); err != nil {
		fmt.Println("  warning: could not restrict folder permissions:", out)
	}
	if err := extractDrivers(filepath.Join(p.data, "drivers")); err != nil {
		return fmt.Errorf("drivers: %w", err)
	}

	cfg, err := loadConfig(p.cfg)
	fresh := err != nil
	if fresh {
		cfg = &config{}
	}
	if importPath == "" && fresh {
		if _, err := os.Stat(labConfigPath()); err == nil {
			importPath = labConfigPath()
		}
	}
	if fresh {
		host, _ := os.Hostname()
		cfg.EdgeID = "edge-" + slugify(host)
		cfg.LocalToken = randomToken(18)
		cfg.Controllers.Listen = "0.0.0.0:47800"
		cfg.Controllers.PlainListen = "0.0.0.0:47801"
		cfg.Controllers.Heartbeat = 30
	}
	cfg.DataDir = filepath.Join(p.data, "data")
	cfg.DriversDir = filepath.Join(p.data, "drivers")
	cfg.LogFile = filepath.Join(p.data, "logs", "edge.log")
	cfg.HTTPListen = firstNonEmpty(cfg.HTTPListen, "0.0.0.0:8080")
	if cfg.HTTPListen == ":8080" {
		cfg.HTTPListen = "0.0.0.0:8080"
	}
	cfg.Uplink.CursorFile, cfg.Controllers.StateFile = "", ""
	if importPath != "" && !fresh {
		fmt.Println("  already installed: keeping the current settings (", p.cfg, ")")
		importPath = ""
	}
	if importPath != "" {
		if err := importOld(cfg, importPath, filepath.Join(p.data, "cert")); err != nil {
			fmt.Println("  warning: could not import", importPath+":", err)
		} else {
			fmt.Println("  imported identity, cloud link, control systems and devices from", importPath)
			os.WriteFile(filepath.Join(filepath.Dir(importPath), "MOVED-TO-VIGIL-EDGE.txt"),
				[]byte("This edge now runs as the \"VIGIL Edge\" program ("+p.exe+").\r\nSettings: "+p.cfg+"\r\n"), 0o644)
		}
	}
	certFile := filepath.Join(p.data, "cert", "edge-cert.pem")
	if _, err := os.Stat(certFile); err != nil {
		if _, err := generateCert(filepath.Join(p.data, "cert"), strings.Join(lanIPs(), ",")); err != nil {
			return fmt.Errorf("certificate: %w", err)
		}
	}
	cfg.Controllers.CertFile, cfg.Controllers.KeyFile = certFile, filepath.Join(p.data, "cert", "edge-key.pem")
	cfg.defaults()
	if err := writeConfig(p.cfg, cfg); err != nil {
		return fmt.Errorf("write settings: %w", err)
	}

	step(4, "Opening the firewall for the local network only")
	if err := setFirewall(cfg, p.exe); err != nil {
		fmt.Println("  warning:", err)
	}

	step(5, "Registering the background task (starts with Windows, restarts if stopped)")
	if err := registerTask(p); err != nil {
		return err
	}
	registerUninstall(p)
	writeShortcuts(cfg)

	step(6, "Starting")
	if out, err := sh("schtasks", "/Run", "/TN", taskName); err != nil {
		return fmt.Errorf("start task: %s", out)
	}
	port := "8080"
	if _, pt, err := net.SplitHostPort(cfg.HTTPListen); err == nil {
		port = pt
	}
	console := "http://localhost:" + port + "/"
	ok := false
	for i := 0; i < 40 && !ok; i++ {
		time.Sleep(500 * time.Millisecond)
		if r, err := (&http.Client{Timeout: time.Second}).Get(console + "api/session"); err == nil {
			r.Body.Close()
			ok = r.StatusCode == 200
		}
	}
	if !ok {
		return fmt.Errorf("the edge did not start: see %s", cfg.LogFile)
	}
	fmt.Printf("\nVIGIL Edge is running.\n\n  Console on this PC:   %s\n", console)
	for _, ip := range lanIPs() {
		fmt.Printf("  From the network:     http://%s:%s/\n", ip, port)
	}
	fmt.Printf("  Edge ID:              %s\n  Settings:             %s\n  Log:                  %s\n", cfg.EdgeID, p.cfg, cfg.LogFile)
	if cfg.Uplink.URL == "" {
		fmt.Println("\nNext: open the console, create its password, then pair with the cloud (Cloud link).")
	}
	if openConsole {
		exec.Command("explorer.exe", console).Start()
	}
	return nil
}

func uninstall(purge bool) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("Windows only")
	}
	if !isAdmin() {
		return fmt.Errorf("run as administrator")
	}
	p := paths()
	sh("schtasks", "/End", "/TN", taskName)
	sh("schtasks", "/Delete", "/TN", taskName, "/F")
	sh("taskkill", "/F", "/IM", "vigil-edge.exe", "/FI", fmt.Sprintf("PID ne %d", os.Getpid()))
	for _, r := range firewallRules {
		sh("netsh", "advfirewall", "firewall", "delete", "rule", "name="+r)
	}
	sh("reg", "delete", `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\VIGILEdge`, "/f")
	for _, s := range shortcutPaths() {
		os.Remove(s)
	}
	// The running program cannot delete itself: leave a one-shot cleanup.
	exec.Command("cmd", "/C", "ping -n 3 127.0.0.1 >nul & rmdir /S /Q \""+p.prog+"\"").Start()
	if purge {
		os.RemoveAll(p.data)
		fmt.Println("Removed the program, its settings and history.")
	} else {
		fmt.Println("Removed the program. Settings and history are kept in", p.data)
	}
	return nil
}

func importOld(cfg *config, path, certDir string) error {
	old, err := loadConfig(path)
	if err != nil {
		return err
	}
	cfg.EdgeID = firstNonEmpty(old.EdgeID, cfg.EdgeID)
	cfg.Site = firstNonEmpty(old.Site, cfg.Site)
	cfg.LocalToken = firstNonEmpty(old.LocalToken, cfg.LocalToken)
	if old.Uplink.URL != "" {
		cfg.Uplink.URL, cfg.Uplink.Token = old.Uplink.URL, old.Uplink.Token
	}
	if cfg.Controllers.Agents == nil {
		cfg.Controllers.Agents = map[string]string{}
	}
	if cfg.Controllers.PlainAgents == nil {
		cfg.Controllers.PlainAgents = map[string]string{}
	}
	for k, v := range old.Controllers.Agents {
		cfg.Controllers.Agents[k] = v
	}
	for k, v := range old.Controllers.PlainAgents {
		cfg.Controllers.PlainAgents[k] = v
	}
	if old.Controllers.Listen != "" {
		cfg.Controllers.Listen = old.Controllers.Listen
	}
	if old.Controllers.PlainListen != "" {
		cfg.Controllers.PlainListen = old.Controllers.PlainListen
	}
	have := map[string]bool{}
	for _, d := range cfg.Devices {
		have[d.ID] = true
	}
	for _, d := range old.Devices {
		if !have[d.ID] {
			cfg.Devices = append(cfg.Devices, d)
		}
	}
	if old.Console.PasswordHash != "" {
		cfg.Console = old.Console
	}
	// Keep the controller certificate, so agents that pinned it keep connecting.
	if old.Controllers.CertFile != "" && old.Controllers.KeyFile != "" {
		if _, err := os.Stat(old.Controllers.CertFile); err == nil {
			copyFile(old.Controllers.CertFile, filepath.Join(certDir, "edge-cert.pem"))
			copyFile(old.Controllers.KeyFile, filepath.Join(certDir, "edge-key.pem"))
		}
	}
	return nil
}

var firewallRules = []string{"VIGIL Edge console", "VIGIL Edge controllers", "VIGIL Edge controllers LAN", "VIGIL Edge discovery"}

// setFirewall (re)creates the inbound rules. Also called by the running edge (as SYSTEM)
// when a control system with a LAN address is added or removed.
func setFirewall(cfg *config, exe string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	for _, r := range firewallRules {
		sh("netsh", "advfirewall", "firewall", "delete", "rule", "name="+r)
	}
	add := func(args ...string) error {
		base := []string{"advfirewall", "firewall", "add", "rule", "dir=in", "action=allow"}
		if !strings.Contains(strings.Join(args, " "), "profile=") {
			base = append(base, "profile=private,domain")
		}
		if out, err := sh("netsh", append(base, args...)...); err != nil {
			return fmt.Errorf("firewall: %s", out)
		}
		return nil
	}
	port := func(listen string) string { _, p, _ := net.SplitHostPort(listen); return p }
	var errs []string
	if p := port(cfg.HTTPListen); p != "" {
		if err := add("name="+firewallRules[0], "protocol=TCP", "localport="+p); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if p := port(cfg.Controllers.Listen); p != "" {
		if err := add("name="+firewallRules[1], "protocol=TCP", "localport="+p); err != nil {
			errs = append(errs, err.Error())
		}
	}
	var ips []string
	for _, ip := range cfg.Controllers.PlainAgents {
		ips = append(ips, ip)
	}
	if p := port(cfg.Controllers.PlainListen); p != "" && len(ips) > 0 {
		// Pinned to the processors' own addresses, so it is safe on every network profile: a site
		// network that Windows marks "Public" must not silently block the control systems.
		if err := add("name="+firewallRules[2], "protocol=TCP", "localport="+p, "remoteip="+strings.Join(ips, ","), "profile=any"); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if exe != "" {
		if err := add("name="+firewallRules[3], "protocol=UDP", "program="+exe); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

func registerTask(p winPaths) error {
	x := `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Author>Pixora</Author><Description>VIGIL Edge: AV and IT monitoring for this site.</Description></RegistrationInfo>
  <Triggers>
    <BootTrigger><Enabled>true</Enabled></BootTrigger>
    <TimeTrigger><StartBoundary>2026-01-01T00:00:00</StartBoundary><Enabled>true</Enabled><Repetition><Interval>PT5M</Interval><StopAtDurationEnd>false</StopAtDurationEnd></Repetition></TimeTrigger>
  </Triggers>
  <Principals><Principal id="Author"><UserId>S-1-5-18</UserId><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>4</Priority>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec><Command>` + xmlEsc(p.exe) + `</Command><Arguments>-config "` + xmlEsc(p.cfg) + `"</Arguments><WorkingDirectory>` + xmlEsc(p.data) + `</WorkingDirectory></Exec>
  </Actions>
</Task>`
	f := filepath.Join(os.TempDir(), "vigil-edge-task.xml")
	if err := os.WriteFile(f, utf16LE(x), 0o600); err != nil {
		return err
	}
	defer os.Remove(f)
	if out, err := sh("schtasks", "/Create", "/TN", taskName, "/XML", f, "/F"); err != nil {
		return fmt.Errorf("register task: %s", out)
	}
	return nil
}

func registerUninstall(p winPaths) {
	key := `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\VIGILEdge`
	set := func(name, typ, val string) { sh("reg", "add", key, "/v", name, "/t", typ, "/d", val, "/f") }
	set("DisplayName", "REG_SZ", "VIGIL Edge")
	set("DisplayVersion", "REG_SZ", version)
	set("Publisher", "REG_SZ", "Pixora")
	set("InstallLocation", "REG_SZ", p.prog)
	set("UninstallString", "REG_SZ", `"`+p.exe+`" uninstall`)
	set("NoModify", "REG_DWORD", "1")
	set("NoRepair", "REG_DWORD", "1")
}

func shortcutPaths() []string {
	pd := firstNonEmpty(os.Getenv("ProgramData"), `C:\ProgramData`)
	pub := firstNonEmpty(os.Getenv("PUBLIC"), `C:\Users\Public`)
	return []string{
		filepath.Join(pd, "Microsoft", "Windows", "Start Menu", "Programs", "VIGIL Edge Console.url"),
		filepath.Join(pub, "Desktop", "VIGIL Edge Console.url"),
	}
}

func writeShortcuts(cfg *config) {
	_, port, _ := net.SplitHostPort(cfg.HTTPListen)
	body := "[InternetShortcut]\r\nURL=http://localhost:" + firstNonEmpty(port, "8080") + "/\r\n"
	for _, s := range shortcutPaths() {
		os.MkdirAll(filepath.Dir(s), 0o755)
		os.WriteFile(s, []byte(body), 0o644)
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func utf16LE(s string) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xFE})
	for _, u := range utf16.Encode([]rune(s)) {
		binary.Write(&b, binary.LittleEndian, u)
	}
	return b.Bytes()
}

func xmlEsc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func slugify(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "pc"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}
