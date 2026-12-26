#!/usr/bin/env python3
"""Throwaway spike driver (board #3216): runs a JSON-lines script against the
WKSpike binary and prints each step's ok/ms and result size (chars/4 tokens)."""
import json, subprocess, sys

def main():
    binary, script = sys.argv[1], sys.argv[2]
    extra = sys.argv[3:]
    steps = [json.loads(l) for l in open(script) if l.strip() and not l.startswith('#')]
    p = subprocess.Popen([binary, *extra], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
    full = {}
    for i, s in enumerate(steps, 1):
        s['id'] = i
        p.stdin.write(json.dumps(s) + '\n'); p.stdin.flush()
        r = json.loads(p.stdout.readline())
        res = r.get('result')
        text = res if isinstance(res, str) else json.dumps(res, ensure_ascii=False)
        full[i] = text
        head = text[:300].replace('\n', ' | ')
        print(f"#{i} {s['cmd']:<10} ok={r.get('ok')} ms={r.get('ms')} tok~{len(text)//4} :: {head}" + ('' if r.get('ok') else f"  ERR {r.get('error')}"))
    p.stdin.write(json.dumps({'id': 0, 'cmd': 'quit'}) + '\n'); p.stdin.flush()
    out = script + '.out.json'
    json.dump(full, open(out, 'w'), ensure_ascii=False, indent=1)
    print('full results:', out)

main()
