import json, sys, re, gzip
src, out = sys.argv[1], sys.argv[2]
d = json.load(open(src))
SUFFIX = re.compile(r'[,. ]+(co\.?,? ?ltd|co|ltd|limited|inc|incorporated|corp|corporation|corporate|llc|l\.l\.c|gmbh|ag|ab|a/s|as|sa|s\.a|bv|b\.v|nv|n\.v|oy|kk|k\.k|plc|pty|pte|spa|s\.p\.a|srl|s\.r\.l|sas|kg|co kg|& co)\.?$', re.I)
def clean(n):
    n = n.split('\n')[0].strip().strip('.,')
    n = re.sub(r'\s+', ' ', n)
    for _ in range(3):
        n2 = SUFFIX.sub('', n).strip(' ,.')
        if n2 == n or not n2: break
        n = n2
    if n.isupper():
        n = ' '.join(w if (len(w) <= 3 and w.isalpha() and not re.search('[AEIOU]', w)) or re.search(r'\d', w) else w.capitalize() for w in n.split(' '))
    return n[:60]
lines = sorted(f'{k.upper()}\t{clean(v)}' for k, v in d.items() if re.fullmatch(r'[0-9A-Fa-f]{6,9}', k))
with gzip.open(out, 'wt', encoding='utf-8', compresslevel=9) as f: f.write('\n'.join(lines) + '\n')
print(len(lines), 'entries')
for l in lines:
    if l[:6] in ('00107F','0005A6','000EDD','C44268','BCAD28'): print(l)
