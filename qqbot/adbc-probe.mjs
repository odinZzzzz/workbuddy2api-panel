import net from 'node:net'
import fs from 'node:fs'
import crypto from 'node:crypto'
const A_CNXN=0x4e584e43,A_AUTH=0x48545541,A_OPEN=0x4e45504f,A_OKAY=0x59414b4f,A_WRTE=0x45545257,A_CLSE=0x45534c43
function pkt(c,a0,a1,d=Buffer.alloc(0)){let s=0;for(const b of d)s=(s+b)>>>0;const h=Buffer.alloc(24);h.writeUInt32LE(c,0);h.writeUInt32LE(a0,4);h.writeUInt32LE(a1,8);h.writeUInt32LE(d.length,12);h.writeUInt32LE(s,16);h.writeUInt32LE((c^0xffffffff)>>>0,20);return Buffer.concat([h,d])}
const KEY='/sdcard/Download/adbkey'
const key=crypto.createPrivateKey({key:fs.readFileSync(KEY),format:'pem'})
let buf=Buffer.alloc(0), authed=false, rid=0, out=[]
const s=net.createConnection({host:'127.0.0.1',port:5555})
s.on('connect',()=>{console.log('TCP_CONNECTED');s.write(pkt(A_CNXN,0x01000000,262144,Buffer.from('host::dsh-probe\0')))})
s.on('data',chunk=>{
  buf=Buffer.concat([buf,chunk])
  while(buf.length>=24){const c=buf.readUInt32LE(0),a0=buf.readUInt32LE(4),a1=buf.readUInt32LE(8),dl=buf.readUInt32LE(12)
    if(buf.length<24+dl)break
    const d=buf.subarray(24,24+dl);buf=buf.subarray(24+dl)
    const nm={0x4e584e43:'CNXN',0x48545541:'AUTH',0x4e45504f:'OPEN',0x59414b4f:'OKAY',0x45545257:'WRTE',0x45534c43:'CLSE'}[c]||c.toString(16)
    if(c===A_AUTH&&a0===1){
      const sig=crypto.sign('sha1',d,{key,padding:crypto.constants.RSA_PKCS1_PADDING})
      console.log('GOT_AUTH_TOKEN len='+d.length+' signing...')
      s.write(pkt(A_AUTH,2,0,sig))
    } else if(c===A_CNXN){
      authed=true; console.log('AUTH_OK CNXN data='+d.toString().slice(0,80))
      s.write(pkt(A_OPEN,1,0,Buffer.from('shell:echo DSH_ADB_OK; id\0')))
    } else if(c===A_OKAY){ rid=a1; console.log('STREAM_OPEN remote='+rid) }
    else if(c===A_WRTE){ out.push(d.toString()); s.write(pkt(A_OKAY,1,rid)) }
    else if(c===A_CLSE){ console.log('STREAM_CLOSE OUTPUT=['+out.join('').trim()+']'); s.end(); setTimeout(()=>process.exit(0),100) }
    else { console.log('PKT '+nm+' a0='+a0+' a1='+a1+' d='+d.toString().slice(0,60)) }
  }
})
s.on('error',e=>{console.log('ERR '+e.message);process.exit(1)})
setTimeout(()=>{if(!authed)console.log('RESULT=AUTH_FAILED (no CNXN)');process.exit(0)},6000)