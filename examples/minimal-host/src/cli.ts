// 명령줄 진입점.
//   node src/cli.ts dev --image-dir <폴더>     샌드박스 서버 + 최소 호스트를 한 번에 띄운다(개발용)
//   node src/cli.ts host                        최소 호스트만 띄운다(환경 변수로 설정)
import { createPrivateKey } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { parseArgs } from 'node:util';
import { startDevelopment } from './dev.ts';
import { startMinimalHost } from './server.ts';

const [command, ...rest] = process.argv.slice(2);

async function waitForSignal() {
  await new Promise<void>((resolve) => { for (const signal of ['SIGINT', 'SIGTERM'] as const) process.once(signal, () => resolve()); });
}

if (command === 'dev') {
  const { values } = parseArgs({ args: rest, options: {
    'image-dir': { type: 'string', default: process.env.SANDBOXER_IMAGE_DIR },
    mode: { type: 'string', default: 'dev' },
    'port-base': { type: 'string', default: '18120' },
    rebuild: { type: 'boolean', default: false },
  } });
  const imageDir = values['image-dir'];
  if (!imageDir || (values.mode !== 'dev' && values.mode !== 'serve')) {
    console.error('usage: node src/cli.ts dev --image-dir <directory> [--mode dev|serve] [--port-base 18120] [--rebuild]');
    process.exit(2);
  }
  const development = await startDevelopment({ imageDir, mode: values.mode, portBase: Number(values['port-base']), rebuild: values.rebuild, say: (line) => console.log(line) });
  console.log(`
Sandbox page   ${development.sandboxUrl}
Example host   ${development.host.url}   (open this, sign in with any name, choose Start sandbox)
Admin console  ${development.adminUrl}/admin/   (name ${development.adminName}, password ${development.adminPassword})
Server log     ${development.logFile}
Press Ctrl+C to stop.`);
  await waitForSignal();
  await development.stop();
} else if (command === 'host') {
  const need = (name: string) => process.env[name] || (console.error('Set ' + name), process.exit(2));
  const running = await startMinimalHost({
    port: Number(process.env.PORT || 3000), listen: process.env.LISTEN || '127.0.0.1',
    hostId: process.env.HOST_ID, hostName: process.env.HOST_NAME, sandboxUrl: need('SANDBOX_URL'),
    signing: { kid: need('SIGNING_KID'), privateKey: createPrivateKey(readFileSync(need('SIGNING_KEY_FILE'))) },
    subjectSecret: need('SUBJECT_SECRET'), diskKeySecret: need('DISK_KEY_SECRET'),
  });
  console.log('Example host listening on ' + running.url);
  await waitForSignal();
  await running.close();
} else {
  console.error('usage: node src/cli.ts dev|host');
  process.exit(2);
}
