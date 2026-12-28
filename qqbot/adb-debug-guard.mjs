// Connection-only guard. Never kills adb server, restarts apps or touches UI.
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
const exec = promisify(execFile);
const adb = process.env.ADB_PATH || 'D:\\ai_tool\\platform-tools\\adb.exe';
const target = process.env.ADB_WIFI_TARGET || '192.168.3.172:5555';
const usbSerial = process.env.ADB_USB_SERIAL || '372b129e';
const statusFile = path.join(path.dirname(fileURLToPath(import.meta.url)), 'adb-debug-status.json');
const forwards = [[18090,8090],[18091,8091],[18092,8092],[18093,8093],[18096,8095]];
let stopped=false, failures=0, previous='';
async function run(args) {
 const { stdout } = await exec(adb,args,{timeout:10000,windowsHide:true,maxBuffer:128*1024});
 return stdout;
}
function publish(state) {
 fs.writeFileSync(statusFile+'.tmp',JSON.stringify({at:new Date().toISOString(),...state},null,2));
 fs.renameSync(statusFile+'.tmp',statusFile);
 const key=JSON.stringify([state.online,state.serial,state.error]);
 if(key!==previous){console.log(JSON.stringify(state));previous=key;}
}
async function listDevices(){
 const output=await run(['devices']);
 return output.split(/\r?\n/).map(l=>l.match(/^(\S+)\s+device\s*$/)?.[1]).filter(Boolean);
}
// 长期首选 WiFi：USB 会拔、会松，WiFi 只要同网就在。
// WiFi 掉了但 USB 还在时，顺手用 USB 把 tcpip 5555 重新立起来再连。
async function ensureWifi(devices){
 if(devices.includes(target))return devices;
 const usb=devices.find(d=>!d.includes(':'));
 if(!usb)return devices;
 try{
  await run(['-s',usb,'tcpip','5555']);
  await new Promise(r=>setTimeout(r,2500));
  await run(['connect',target]).catch(()=>{});
  console.log(JSON.stringify({at:new Date().toISOString(),action:'wifi_rebuilt',via:usb,target}));
  return await listDevices();
 }catch(e){
  console.log(JSON.stringify({at:new Date().toISOString(),action:'wifi_rebuild_failed',via:usb,error:e.message.slice(0,160)}));
  return devices;
 }
}
async function cycle(){
 let serial='';
 try {
  let devices=await listDevices();
  if(!devices.length){
   await run(['connect',target]).catch(()=>{});
   devices=await listDevices();
  }
  devices=await ensureWifi(devices);
  // WiFi 优先；没有 WiFi 才回落到 USB 真机序列号。不选无关设备。
  serial=devices.includes(target)?target:(devices.includes(usbSerial)?usbSerial:'');
  if(!serial)throw Error('目标手机调试端口未连通；等待USB或WiFi调试开启');
  for(const [local,remote] of forwards){
   const fwNow=await run(['forward','--list']);
   const lines=fwNow.split(/\r?\n/).filter(l=>l.split(/\s+/)[1]===`tcp:${local}`);
   if(lines.some(l=>l.trim()===`${serial} tcp:${local} tcp:${remote}`))continue;
   // 换通道（USB↔WiFi）后旧转发仍绑在旧序列号上：只清自家那几条，别动别人设备。
   const owned=lines.filter(l=>[usbSerial,target].includes(l.split(/\s+/)[0]));
   if(lines.length&&owned.length!==lines.length)throw Error(`本机端口${local}已有其他设备转发，未覆盖`);
   if(owned.length){
    await run(['forward','--remove',`tcp:${local}`]).catch(()=>{});
    // 释放 socket 需要一瞬间，立刻重绑会报 cannot rebind existing socket。
    await new Promise(r=>setTimeout(r,200));
   }
   await run(['-s',serial,'forward',`tcp:${local}`,`tcp:${remote}`]);
  }
  const rv=await run(['-s',serial,'reverse','--list']);
  for(const port of [18094,18095]){
   if(!rv.split(/\r?\n/).some(l=>l.trim().endsWith(`tcp:${port} tcp:${port}`))){
    await run(['-s',serial,'reverse','--no-rebind',`tcp:${port}`,`tcp:${port}`]);
   }
  }
  failures=0;publish({online:true,serial,forwards:forwards.length,reverse:2});
 }catch(e){failures++;publish({online:false,serial:serial||null,error:e.message.slice(0,200)});}
 if(!stopped)setTimeout(cycle,failures?Math.min(120000,15000*2**Math.min(failures-1,3)):15000);
}
for(const sig of ['SIGTERM','SIGINT'])process.on(sig,()=>{stopped=true;process.exit(0)});
cycle();
