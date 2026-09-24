import json, glob, os
for p in sorted(glob.glob(os.path.join(os.path.dirname(__file__) or '.', 'predictions', '*.json'))):
    d = json.load(open(p))
    fs = d['findings'] or []
    print(os.path.basename(p), len(fs))
    for f in fs:
        layers = [l['kind'] + ':' + l['attempts'] for l in (f['layers'] or [])]
        print('   ', f"{f['attempts']} {f.get('attempts_by_class') or ''} layers={layers} host={f.get('host','')}{' UNRES' if f.get('host_unresolved') else ''} flags={f.get('flags')}")
