import { cp, mkdir, readFile, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import { createRequire } from 'node:module';
import ts from 'typescript';

const root = dirname(createRequire(import.meta.url).resolve('unkernel/package.json'));

// SDK에 내장된 워커(중첩 CPU 워커 포함)를 같은 출처의 정적 모듈로 내보낸다.
export async function copySDK(destination: string) {
  const dist = join(root, 'dist');
  await mkdir(destination, { recursive: true });
  for (const file of [
    '_chunks/core.mjs',
    '_chunks/vk-host.mjs',
    '_chunks/vk-shader.mjs',
    'unkernel.wasm',
    'virgl.mjs',
    'virgl.wasm',
    'kwvk-naga.wasm',
  ]) {
    await mkdir(dirname(join(destination, file)), { recursive: true });
    await cp(join(dist, file), join(destination, file));
  }
  const workers = new Map<string, string>();
  function extract(source: string): string {
    const ast = ts.createSourceFile(
      'module.mjs',
      source,
      ts.ScriptTarget.Latest,
      true,
      ts.ScriptKind.JS,
    );
    const edits: { start: number; end: number; name: string }[] = [];
    function visit(node: ts.Node) {
      if (ts.isNewExpression(node) && node.expression.getText(ast) === 'Worker') {
        const arg = node.arguments?.[0];
        if (
          !arg ||
          !ts.isCallExpression(arg) ||
          arg.arguments.length !== 1 ||
          !ts.isStringLiteralLike(arg.arguments[0])
        )
          throw Error('Unknown SDK worker constructor');
        const script = arg.arguments[0].text;
        const name = /^\/\*unkernel-worker:(web|webcpu|webwasi)\*\//.exec(script)?.[1];
        if (!name) throw Error('Unknown SDK worker module');
        const code = extract(script);
        if (workers.has(name) && workers.get(name) !== code)
          throw Error('Conflicting SDK worker code');
        workers.set(name, code);
        edits.push({ start: arg.getStart(ast), end: arg.end, name });
        return;
      }
      ts.forEachChild(node, visit);
    }
    visit(ast);
    if (!edits.length) return source;
    const urls = edits.map(({ name }) => '/sdk/' + name + '-worker.mjs');
    for (const { start, end, name } of edits.reverse()) {
      source =
        source.slice(0, start) + 'workerURL("/sdk/' + name + '-worker.mjs")' + source.slice(end);
    }
    return (
      'const workerPaths=' +
      JSON.stringify(urls) +
      ';\n' +
      'const workerPolicy=globalThis.trustedTypes?.createPolicy("sandboxer-workers",{createScriptURL(path){if(!workerPaths.includes(path))throw Error("Invalid worker URL");return path}});\n' +
      'function workerURL(path){return workerPolicy?.createScriptURL(path) ?? path}\n' +
      source
    );
  }
  const entry = extract(await readFile(join(dist, 'web.mjs'), 'utf8'));
  if (workers.size !== 3) throw Error('Unexpected pinned SDK worker layout');
  await writeFile(join(destination, 'web.mjs'), entry);
  for (const [name, code] of workers) {
    let source = code;
    if (name === 'web') {
      // 고정 SDK의 직렬화 가능한 네트워크 설정에는 lookup 함수가 없다. VM 워커의 백엔드에 연결한다.
      const ast = ts.createSourceFile(
        'vm.mjs',
        code,
        ts.ScriptTarget.Latest,
        true,
        ts.ScriptKind.JS,
      );
      const factories: ts.CallExpression[] = [];
      // 디스크 등록부(`http`와 `data` 두 종류만 든 객체). 여기에 sandboxer 디스크 종류를 더한다.
      const registries: ts.ObjectLiteralExpression[] = [];
      function visit(node: ts.Node) {
        if (
          ts.isObjectLiteralExpression(node) &&
          node.properties.length === 2 &&
          node.properties.every((p) => ts.isMethodDeclaration(p)) &&
          node.properties.map((p) => p.name?.getText(ast)).sort().join() === 'data,http'
        )
          registries.push(node);
        if (
          ts.isPropertyAssignment(node) &&
          node.name.getText(ast) === 'wisp' &&
          ts.isArrowFunction(node.initializer)
        ) {
          const call = node.initializer.body;
          if (
            ts.isCallExpression(call) &&
            call.arguments[0] &&
            ts.isPropertyAccessExpression(call.arguments[0]) &&
            call.arguments[0].name.text === 'servers'
          )
            factories.push(call);
        }
        ts.forEachChild(node, visit);
      }
      visit(ast);
      if (factories.length !== 1) throw Error('Unexpected Wisp worker factory');
      if (registries.length !== 1) throw Error('Unexpected disk registry in the SDK worker');
      const factory = factories[0];
      const registry = registries[0];
      // 등록부는 Wisp 공장보다 앞에 있을 수도, 뒤에 있을 수도 있어 위치가 큰 쪽부터 바꾼다.
      const edits = [
        {
          start: factory.getStart(ast),
          end: factory.end,
          // 서버가 null로 답하면(상위 프록시 모드) 원래 백엔드의 가상 주소 lookup으로 넘어간다.
          // 운영 서버는 이름 풀이에도 프록시 세션이 필요하다. Wisp 주소(servers)에 든 세션 id를 헤더로 보내도록 넘긴다.
          text:
            '((b)=>{const v=b.lookup.bind(b);return Object.assign(b,{lookup:(n)=>resolveGuestName(n,v,' +
            factory.arguments[0].getText(ast) +
            ')})})(' +
            factory.getText(ast) +
            ')',
        },
        {
          start: registry.end - 1,
          end: registry.end - 1,
          // 암호화된 IndexedDB 디스크. 명세는 페이지의 storage 모듈이 만든다.
          text: ',async sandboxer(e,t){return openSandboxerDisk(e,t)}',
        },
      ].sort((a, b) => b.start - a.start);
      source = code;
      for (const { start, end, text } of edits) source = source.slice(0, start) + text + source.slice(end);
      source =
        "import {resolveGuestName} from './guest-dns.mjs';\n" +
        "import {openSandboxerDisk} from './worker-disk.mjs';\n" +
        source;
    }
    await writeFile(join(destination, name + '-worker.mjs'), source);
  }
  const dnsModule = await readFile(new URL('./guest-dns.ts', import.meta.url), 'utf8');
  await writeFile(
    join(destination, 'guest-dns.mjs'),
    ts.transpileModule(dnsModule, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    }).outputText,
  );
  // 저장소 디스크 모듈. VM 워커가 가져다 쓰므로 페이지 번들과 따로 같은 출처의 정적 모듈로 내보낸다.
  for (const name of ['block-crypto', 'idb-disk', 'worker-disk']) {
    const module = await readFile(new URL('./src/storage/' + name + '.ts', import.meta.url), 'utf8');
    const output = ts.transpileModule(module, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    }).outputText;
    const rewritten = output.replace(/(from\s+['"]\.\/[\w-]+)\.ts(['"])/g, '$1.mjs$2');
    if (/\.ts['"]/.test(rewritten)) throw Error('Unrewritten TypeScript import in ' + name);
    await writeFile(join(destination, name + '.mjs'), rewritten);
  }
  for (const file of ['LICENSE', 'LICENSE-MIT', 'THIRD-PARTY.md'])
    await cp(join(root, file), join(destination, file));
}
