# Writes the plugin's images and profile, then the installable file build/Watchtower.streamDeckPlugin.
import json, zipfile, struct, zlib, os, uuid
HERE=os.path.dirname(os.path.abspath(__file__))
NAME='com.watchtower.deck.sdPlugin'
P=os.path.join(HERE,NAME)
OUT=os.path.join(os.path.dirname(HERE),'build','Watchtower.streamDeckPlugin')
def png(path, n):
    # the lighthouse mark: night, a white tower, an orange lamp
    rows=b''
    for y in range(n):
        rows+=b'\0'
        for x in range(n):
            u,v=x/n,y/n; c=(10,16,36,255)
            if v>.8: c=(27,99,181,255)
            if .3<v<.85 and abs(u-.5)<.07+(v-.3)*.12: c=(242,242,242,255) if int(v*10)%2 else (232,85,61,255)
            if .18<v<=.3 and abs(u-.5)<.08: c=(255,159,10,255)
            if .08<v<=.18 and abs(u-.5)<(v-.08)*1.1: c=(232,85,61,255)
            rows+=bytes(c)
    def ch(t,d): return struct.pack('>I',len(d))+t+d+struct.pack('>I',zlib.crc32(t+d))
    open(path,'wb').write(b'\x89PNG\r\n\x1a\n'+ch(b'IHDR',struct.pack('>IIBBBBB',n,n,8,6,0,0,0))+ch(b'IDAT',zlib.compress(rows))+ch(b'IEND',b''))
for name,n in [('plugin',256),('plugin@2x',512),('key',72),('key@2x',144)]: png(f'{P}/img/{name}.png',n)
mark='<svg xmlns="http://www.w3.org/2000/svg" width="{0}" height="{0}" viewBox="0 0 20 20"><path d="M8 18l1-10h2l1 10zM8 7V4l2-2 2 2v3z" fill="#fff"/></svg>'
open(f'{P}/img/action.svg','w').write(mark.format(20)); open(f'{P}/img/category.svg','w').write(mark.format(28))
state={"FFamily":"","FSize":"18","FStyle":"","FUnderline":"off","Image":"","Title":"","TitleAlignment":"middle","TitleColor":"#ffffff","TitleShow":""}
acts={f'{c},{r}':{"Name":"Live key","Settings":{},"State":0,"States":[state],"UUID":"com.watchtower.deck.cell"} for c in range(8) for r in range(4)}
prof={"Actions":acts,"DeviceModel":"20GAT9901","Name":"Watchtower","Version":"1.0"}
d=str(uuid.uuid5(uuid.NAMESPACE_DNS,'deck.watchtower')).upper()+'.sdProfile'
os.makedirs(f'{P}/profiles',exist_ok=True)
with zipfile.ZipFile(f'{P}/profiles/Watchtower.streamDeckProfile','w',zipfile.ZIP_DEFLATED) as z: z.writestr(f'{d}/manifest.json',json.dumps(prof))
os.makedirs(os.path.dirname(OUT),exist_ok=True)
with zipfile.ZipFile(OUT,'w',zipfile.ZIP_DEFLATED) as z:
    for root,dirs,fs in os.walk(P):
        dirs.sort()
        for f in sorted(fs):
            if f.startswith('.'): continue  # .DS_Store
            path=os.path.join(root,f); z.write(path,os.path.relpath(path,HERE))
print(os.path.relpath(OUT))
