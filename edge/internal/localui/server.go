// Package localui serves the edge's LAN API and a minimal status page that keep
// working with no internet: technicians open http://<edge-ip>:8080 on site.
package localui

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/pixora/vigil/edge/internal/ctrlgw"
	"github.com/pixora/vigil/edge/internal/engine"
)

// Server wires the HTTP handlers.
type Server struct {
	Engine  *engine.Engine
	Gateway *ctrlgw.Gateway
	Uplink  interface{ Status() map[string]any }
	// Discovery returns the latest scan (time, devices); nil when discovery is off.
	Discovery func() (time.Time, any)
	Token     string // required as Bearer token for commands
	EdgeID    string
	Version   string
}

// Handler returns the HTTP mux.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("POST /api/devices/{id...}", s.command)
	mux.HandleFunc("GET /", s.page)
	return mux
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"edge":        s.EdgeID,
		"version":     s.Version,
		"time":        time.Now().UTC(),
		"uplink":      s.Uplink.Status(),
		"devices":     s.Engine.Snapshots(),
		"controllers": s.Gateway.Agents(),
		"discovery":   s.discovery(),
	})
}

func (s *Server) discovery() any {
	if s.Discovery == nil {
		return nil
	}
	at, list := s.Discovery()
	return map[string]any{"time": at, "devices": list}
}

type commandReq struct {
	Action string         `json:"action"`
	Args   map[string]any `json:"args"`
}

// command handles POST /api/devices/<id> and POST /api/devices/<agent>/<dev>.
func (s *Server) command(w http.ResponseWriter, r *http.Request) {
	if s.Token == "" || r.Header.Get("Authorization") != "Bearer "+s.Token {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "local token required"})
		return
	}
	var req commandReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil || req.Action == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body must be {\"action\":..., \"args\":{...}}"})
		return
	}
	id := r.PathValue("id")
	var err error
	if agent, dev, ok := strings.Cut(id, "/"); ok {
		err = s.Gateway.Command(agent, dev, req.Action, req.Args, 10*time.Second)
	} else {
		err = s.Engine.Command(id, req.Action, req.Args)
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]string{"result": "ok"})
	case errors.Is(err, engine.ErrNoDevice):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(page))
}

const page = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>VIGIL Edge</title><style>
body{font-family:system-ui,sans-serif;margin:0;background:#F4F6F9;color:#0F172A}
header{background:#0F172A;color:#fff;padding:14px 20px;font-weight:700;letter-spacing:.06em}
main{padding:20px;max-width:1100px;margin:auto}table{width:100%;border-collapse:collapse;background:#fff}
td,th{padding:8px 10px;border-bottom:1px solid #E2E8F0;text-align:left;font-size:14px}
.ok{color:#166534;font-weight:600}.bad{color:#991B1B;font-weight:600}h2{font-size:16px;margin:24px 0 8px}
</style></head><body><header>VIGIL Edge · local view</header><main>
<p id="up">Loading…</p><h2>Devices on drivers</h2><table id="dev"></table>
<h2>Control systems</h2><table id="ctl"></table></main>
<script>
function esc(s){return String(s??"").replace(/[&<>"]/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;"}[c]))}
async function load(){const s=await (await fetch('/api/status')).json();
document.getElementById('up').textContent='Edge '+s.edge+' · platform link: '+(s.uplink.mode==='offline-only'?'offline-only site':(s.uplink.connected?'connected':'offline, buffering locally'));
document.getElementById('dev').innerHTML='<tr><th>Device</th><th>Room</th><th>Status</th><th>Data</th></tr>'+s.devices.map(d=>'<tr><td>'+esc(d.name||d.id)+'</td><td>'+esc(d.room)+'</td><td class="'+(d.online?'ok':'bad')+'">'+(d.online?'Online':'Offline')+'</td><td>'+esc(JSON.stringify(d.points))+'</td></tr>').join('');
document.getElementById('ctl').innerHTML='<tr><th>Controller</th><th>Platform</th><th>Status</th><th>Health</th></tr>'+s.controllers.map(a=>'<tr><td>'+esc(a.id)+'</td><td>'+esc(a.platform+' '+a.model)+'</td><td class="'+(a.connected?'ok':'bad')+'">'+(a.connected?'Connected':'Disconnected')+'</td><td>'+esc(JSON.stringify(a.health))+'</td></tr>').join('');}
load();setInterval(load,5000);
</script></body></html>`
