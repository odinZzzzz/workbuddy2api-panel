import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { ADMIN, summary, startReporter } from './selfthink-report.mjs';
test('only completed selfthink records, honest fallback status', () => {
 assert.equal(ADMIN,941628696);
 assert.equal(summary('2026/11/16 20:15:00 [qqbot] tool: x'),null);
 assert.equal(summary('[selfthink] 已启动'),null);
 assert.match(summary('2026/11/16 20:15:00 [qqbot] [selfthink] 完成（4s）: 试到一半没词了'),/未完成/);
});
test('no historical replay, durable cursor, retry after send failure, dispose',async()=>{
 const dir=fs.mkdtempSync(path.join(os.tmpdir(),'selfthink-report-'));
 const logFile=path.join(dir,'bot.log'),stateFile=path.join(dir,'cursor.json');
 const line='2026/11/16 20:15:00 [qqbot] [selfthink] 完成（4s）: 试到一半没词了\n';
 fs.writeFileSync(logFile,line);
 const sent=[];let fail=true;
 const r=startReporter({logFile,stateFile,watch:false,onError(){},send:async t=>{if(fail)throw Error('network');sent.push(t);}});
 await r.tick();assert.equal(sent.length,0);
 fs.appendFileSync(logFile,line);await r.tick();assert.equal(sent.length,0);
 fail=false;await r.tick();await r.tick();assert.equal(sent.length,1);r.close();
 const r2=startReporter({logFile,stateFile,watch:false,send:async t=>sent.push(t)});
 await r2.tick();assert.equal(sent.length,1);r2.close();
});
