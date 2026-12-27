import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { mkdirSync, mkdtempSync, symlinkSync, writeFileSync, existsSync, readFileSync, readdirSync } from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import zlib from 'node:zlib';
import * as tar from 'tar';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';

const freePort = () =>
  new Promise<number>((resolve) => {
    const s = net.createServer().listen(0, () => {
      const { port } = s.address() as net.AddressInfo;
      s.close(() => resolve(port));
    });
  });

const root = mkdtempSync(path.join(os.tmpdir(), 'sctest-'));
const siteDir = path.join(root, 'site');
const outside = path.join(root, 'outside');
mkdirSync(outside);
writeFileSync(path.join(outside, 'secret.txt'), 'secret');

const adminPort = await freePort();
const sitePort = await freePort();
const PASSWORD = 'correct-horse';
// Black-box tests: they start the compiled binary (SERVERCHEN_BIN, default ./serverchen in the repo root).
const BIN = process.env.SERVERCHEN_BIN ?? path.resolve(import.meta.dirname, '../serverchen');
const childEnv = {
  PATH: process.env.PATH ?? '',
  TMPDIR: root,
  SITE_DIR: siteDir,
  ADMIN_PORT: String(adminPort),
  SITE_PORT: String(sitePort),
  ADMIN_PASSWORD: PASSWORD,
  MAX_EXTRACT_MB: '1',
  VERSIONS_DIR: path.join(root, 'versions'),
};

const A = `http://127.0.0.1:${adminPort}`;
const S = `http://127.0.0.1:${sitePort}`;
const bearer = { Authorization: `Bearer ${PASSWORD}` };
const api = (method: string, p: string, body?: BodyInit, headers: Record<string, string> = {}) =>
  fetch(A + p, { method, body, headers: { ...bearer, ...headers } });
const q = encodeURIComponent;

/** Minimal "stored" zip writer so tests need no zip tool. */
function makeZip(files: Record<string, string>): Buffer {
  const locals: Buffer[] = [];
  const central: Buffer[] = [];
  let offset = 0;
  for (const [name, content] of Object.entries(files)) {
    const n = Buffer.from(name);
    const data = Buffer.from(content);
    const crc = zlib.crc32(data);
    const lh = Buffer.alloc(30);
    lh.writeUInt32LE(0x04034b50, 0);
    lh.writeUInt16LE(20, 4);
    lh.writeUInt32LE(crc, 14);
    lh.writeUInt32LE(data.length, 18);
    lh.writeUInt32LE(data.length, 22);
    lh.writeUInt16LE(n.length, 26);
    const ch = Buffer.alloc(46);
    ch.writeUInt32LE(0x02014b50, 0);
    ch.writeUInt16LE(20, 4);
    ch.writeUInt16LE(20, 6);
    ch.writeUInt32LE(crc, 16);
    ch.writeUInt32LE(data.length, 20);
    ch.writeUInt32LE(data.length, 24);
    ch.writeUInt16LE(n.length, 28);
    ch.writeUInt32LE(offset, 42);
    locals.push(lh, n, data);
    central.push(ch, n);
    offset += 30 + n.length + data.length;
  }
  const cd = Buffer.concat(central);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(Object.keys(files).length, 8);
  end.writeUInt16LE(Object.keys(files).length, 10);
  end.writeUInt32LE(cd.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, cd, end]);
}

async function makeTgz(files: Record<string, string | Buffer>, mtime?: Date): Promise<Buffer> {
  const dir = mkdtempSync(path.join(root, 'tgz-'));
  for (const [name, content] of Object.entries(files)) {
    mkdirSync(path.dirname(path.join(dir, name)), { recursive: true });
    writeFileSync(path.join(dir, name), content);
  }
  const chunks: Buffer[] = [];
  for await (const c of tar.c({ gzip: true, cwd: dir, ...(mtime && { mtime }) }, Object.keys(files).map((f) => f.split('/')[0]))) chunks.push(c as Buffer);
  return Buffer.concat(chunks);
}

let child: ChildProcess;
beforeAll(async () => {
  mkdirSync(siteDir);
  child = spawn(BIN, [], { env: childEnv, stdio: 'inherit' });
  for (let i = 0; ; i++) {
    try {
      await fetch(`${A}/`);
      return;
    } catch {
      if (i > 100) throw new Error(`${BIN} did not start`);
      await new Promise((r) => setTimeout(r, 50));
    }
  }
});
afterAll(() => child?.kill());

describe('auth', () => {
  it('rejects requests without credentials', async () => {
    expect((await fetch(`${A}/api/files`)).status).toBe(401);
    expect((await fetch(`${A}/api/files`, { headers: { Authorization: 'Bearer nope' } })).status).toBe(401);
  });

  it('serves the UI without auth', async () => {
    expect((await fetch(`${A}/`)).status).toBe(200);
  });

  it('logs in with the password only and uses the session cookie', async () => {
    const bad = await fetch(`${A}/api/login`, { method: 'POST', body: JSON.stringify({ password: 'wrong' }) });
    expect(bad.status).toBe(401);
    const ok = await fetch(`${A}/api/login`, { method: 'POST', body: JSON.stringify({ password: PASSWORD }) });
    expect(ok.status).toBe(200);
    const cookie = ok.headers.get('set-cookie')!;
    expect(cookie).toMatch(/HttpOnly/);
    expect(cookie).toMatch(/SameSite=Strict/);
    const r = await fetch(`${A}/api/files`, { headers: { Cookie: cookie.split(';')[0] } });
    expect(r.status).toBe(200);
  });

  it('refuses cross-origin state-changing requests', async () => {
    const r = await api('POST', '/api/mkdir?path=evil', undefined, { Origin: 'http://127.0.0.1:1' });
    expect(r.status).toBe(403);
    expect(existsSync(path.join(siteDir, 'evil'))).toBe(false);
    const same = await api('POST', '/api/mkdir?path=same-origin-ok', undefined, { Origin: A });
    expect(same.status).toBe(200);
  });
});

describe('files', () => {
  it('writes, lists, downloads and deletes', async () => {
    expect((await api('PUT', '/api/file?path=docs/a.txt', 'hello')).status).toBe(200);
    const list = await (await api('GET', '/api/files?path=docs')).json();
    expect(list.entries).toMatchObject([{ name: 'a.txt', type: 'file', size: 5 }]);
    expect(await (await api('GET', '/api/file?path=docs/a.txt')).text()).toBe('hello');
    expect((await api('PUT', '/api/file?path=docs/a.txt', 'v2')).status).toBe(200); // overwrite
    expect(readFileSync(path.join(siteDir, 'docs/a.txt'), 'utf8')).toBe('v2');
    expect((await api('DELETE', '/api/file?path=docs')).status).toBe(200);
    expect(existsSync(path.join(siteDir, 'docs'))).toBe(false);
  });

  it('downloads a folder as zip, skipping symlinks and temp files', async () => {
    await api('PUT', '/api/file?path=zdir/a.txt', 'aaa');
    await api('PUT', '/api/file?path=zdir/sub/b.txt', 'bbb');
    symlinkSync(outside, path.join(siteDir, 'zdir/evil'));
    const r = await api('GET', '/api/zip?path=zdir');
    expect(r.status).toBe(200);
    expect(r.headers.get('content-type')).toBe('application/zip');
    const buf = Buffer.from(await r.arrayBuffer());
    expect(buf.subarray(0, 2).toString()).toBe('PK');
    const text = buf.toString('latin1');
    expect(text).toContain('sub/b.txt');
    expect(text).not.toContain('secret');
    expect((await api('GET', '/api/zip-progress?id=none')).status).toBe(200);
    expect((await api('GET', '/api/zip?path=nope')).status).toBe(404);
  });

  it('refuses traversal, symlink escapes and deleting the root', async () => {
    expect((await api('GET', `/api/files?path=${q('../..')}`)).status).toBe(400);
    expect((await api('PUT', `/api/file?path=${q('../x')}`, 'x')).status).toBe(400);
    symlinkSync(outside, path.join(siteDir, 'link'));
    expect((await api('PUT', '/api/file?path=link/pwn.txt', 'x')).status).toBe(400);
    expect(existsSync(path.join(outside, 'pwn.txt'))).toBe(false);
    expect((await api('DELETE', '/api/file?path=')).status).toBe(400);
    expect((await api('DELETE', '/api/file?path=.')).status).toBe(400);
    expect(existsSync(siteDir)).toBe(true);
  });

  it('leaves no temp files behind and hides them', async () => {
    await api('PUT', '/api/file?path=t/f.txt', 'x');
    const names = (await (await api('GET', '/api/files?path=t')).json()).entries.map((e: { name: string }) => e.name);
    expect(names).toEqual(['f.txt']);
  });
});

describe('extract', () => {
  it('extracts zip and tar.gz, with and without strip', async () => {
    const zip = makeZip({ 'mysite/index.html': 'hi', 'mysite/sub/a.txt': 'a' });
    expect((await api('POST', '/api/extract?path=z0', zip)).status).toBe(200);
    expect(existsSync(path.join(siteDir, 'z0/mysite/index.html'))).toBe(true);
    expect((await api('POST', '/api/extract?path=z1&strip=1', zip)).status).toBe(200);
    expect(readFileSync(path.join(siteDir, 'z1/sub/a.txt'), 'utf8')).toBe('a');

    const tgz = await makeTgz({ 'mysite/index.html': 'hi', 'mysite/sub/a.txt': 'a' });
    expect((await api('POST', '/api/extract?path=t1&strip=1', tgz)).status).toBe(200);
    expect(readFileSync(path.join(siteDir, 't1/index.html'), 'utf8')).toBe('hi');
  });

  it('empties the target folder before extracting', async () => {
    await api('PUT', '/api/file?path=clean/old.txt', 'old');
    await api('POST', '/api/extract?path=clean', makeZip({ 'new.txt': 'n' }));
    expect(existsSync(path.join(siteDir, 'clean/old.txt'))).toBe(false);
    expect(readFileSync(path.join(siteDir, 'clean/new.txt'), 'utf8')).toBe('n');
  });

  it('keeps old content when extraction fails', async () => {
    await api('PUT', '/api/file?path=keep/old.txt', 'old');
    const r = await api('POST', '/api/extract?path=keep', 'not an archive');
    expect(r.status).toBe(422);
    expect(readFileSync(path.join(siteDir, 'keep/old.txt'), 'utf8')).toBe('old');
  });

  it('skips macOS metadata files', async () => {
    const zip = makeZip({ 'a.txt': 'a', '__MACOSX/._a.txt': 'x', '._b': 'x' });
    await api('POST', '/api/extract?path=mac', zip);
    expect((await (await api('GET', '/api/files?path=mac')).json()).entries.map((e: { name: string }) => e.name)).toEqual(['a.txt']);
  });

  it('rejects path traversal in zip', async () => {
    const r = await api('POST', '/api/extract?path=ez', makeZip({ '../../escape.txt': 'pwn' }));
    expect(r.status).toBe(422);
    expect(existsSync(path.join(root, 'escape.txt'))).toBe(false);
  });

  it('does not write outside the site dir for tar traversal', async () => {
    const evil = Buffer.from(
      zlib.gzipSync(
        (() => {
          const name = Buffer.alloc(100);
          name.write('../tar-escape.txt');
          const h = Buffer.alloc(512);
          name.copy(h, 0);
          h.write('0000644\0', 100);
          h.write('0000000\0', 108);
          h.write('0000000\0', 116);
          h.write('00000000003\0', 124);
          h.write('00000000000\0', 136);
          h.write('        ', 148);
          h.write('0', 156);
          h.write('ustar\0' + '00', 257);
          let sum = 0;
          for (const b of h) sum += b;
          h.write(sum.toString(8).padStart(6, '0') + '\0 ', 148);
          return Buffer.concat([h, Buffer.from('pwn\0'.padEnd(512, '\0')), Buffer.alloc(1024)]);
        })(),
      ),
    );
    await api('POST', '/api/extract?path=et', evil);
    expect(existsSync(path.join(root, 'tar-escape.txt'))).toBe(false);
    expect(existsSync(path.join(siteDir, 'tar-escape.txt'))).toBe(false);
  });

  it('rejects junk and leaves no folder', async () => {
    const r = await api('POST', '/api/extract?path=junk', 'not an archive');
    expect(r.status).toBe(422);
    expect(existsSync(path.join(siteDir, 'junk'))).toBe(false);
  });

  it('caps the extracted size (zip bomb)', async () => {
    const big = 'a'.repeat(2 * 1024 * 1024);
    expect((await api('POST', '/api/extract?path=bomb1', makeZip({ 'big.txt': big }))).status).toBe(413);
    const tgz = await makeTgz({ 'big.txt': big });
    expect((await api('POST', '/api/extract?path=bomb2', tgz)).status).toBe(413);
  });
});

describe('site', () => {
  it('serves files, directory indexes and 404s', async () => {
    await api('PUT', '/api/file?path=index.html', '<h1>home</h1>');
    await api('PUT', '/api/file?path=about/index.html', 'about');
    await api('PUT', '/api/file?path=.well-known/x.txt', 'wk');
    expect(await (await fetch(`${S}/`)).text()).toBe('<h1>home</h1>');
    expect(await (await fetch(`${S}/about/`)).text()).toBe('about');
    expect((await fetch(`${S}/.well-known/x.txt`)).status).toBe(200);
    expect((await fetch(`${S}/missing`)).status).toBe(404);
    expect((await fetch(`${S}/`, { method: 'POST' })).status).toBe(405);
  });

  it('counts page views per hour', async () => {
    const last = async () => (await (await api('GET', '/api/stats')).json()).hours.at(-1);
    const before = await last();
    await (await fetch(`${S}/about/`)).text();
    await (await fetch(`${S}/missing`)).text();
    const after = await last();
    expect(after.views - before.views).toBe(1);
    expect(after.s2xx - before.s2xx).toBe(1);
    expect(after.s4xx - before.s4xx).toBe(1);
    expect(after.s5xx - before.s5xx).toBe(0);
  });

  it('serves a custom 404.html', async () => {
    await api('PUT', '/api/file?path=404.html', 'custom 404');
    const r = await fetch(`${S}/nope`);
    expect(r.status).toBe(404);
    expect(await r.text()).toBe('custom 404');
  });

  it('refuses traversal, symlink escapes and temp files', async () => {
    const raw = (p: string) =>
      new Promise<number>((resolve) => {
        const s = net.connect(sitePort, '127.0.0.1', () => s.write(`GET ${p} HTTP/1.0\r\n\r\n`));
        let d = '';
        s.on('data', (c) => (d += c));
        s.on('close', () => resolve(Number(d.split(' ')[1])));
      });
    expect(await raw('/../outside/secret.txt')).toBeGreaterThanOrEqual(403);
    expect(await raw('/%2e%2e/outside/secret.txt')).toBeGreaterThanOrEqual(403);
    expect(await raw('/link/secret.txt')).toBe(403);
    writeFileSync(path.join(siteDir, '.sctmp-abc'), 'partial');
    expect((await fetch(`${S}/.sctmp-abc`)).status).toBe(404);
  });

  it('does not answer 304 for a file older than the client copy', async () => {
    await api('PUT', '/api/file?path=cond.txt', 'x');
    const r = await fetch(`${S}/cond.txt`);
    const later = new Date(Date.parse(r.headers.get('last-modified')!) + 3_600_000).toUTCString();
    expect((await fetch(`${S}/cond.txt`, { headers: { 'If-Modified-Since': later } })).status).toBe(200);
  });

  it('serves byte ranges and HEAD', async () => {
    await api('PUT', '/api/file?path=range.txt', '0123456789');
    const part = await fetch(`${S}/range.txt`, { headers: { Range: 'bytes=2-4' } });
    expect(part.status).toBe(206);
    expect(await part.text()).toBe('234');
    const head = await fetch(`${S}/range.txt`, { method: 'HEAD' });
    expect(head.status).toBe(200);
    expect(head.headers.get('content-length')).toBe('10');
    expect(await head.text()).toBe('');
  });

  it('supports conditional GET', async () => {
    const first = await fetch(`${S}/about/`);
    const lm = first.headers.get('last-modified')!;
    const etag = first.headers.get('etag')!;
    expect(lm).toBeTruthy();
    expect(etag).toBeTruthy();
    expect((await fetch(`${S}/about/`, { headers: { 'If-None-Match': etag } })).status).toBe(304);
    expect((await fetch(`${S}/about/`, { headers: { 'If-None-Match': '"other"' } })).status).toBe(200);
    // date-only clients: exact match, and only for a file that has been stable for 2 s
    await new Promise((r) => setTimeout(r, 2100));
    expect((await fetch(`${S}/about/`, { headers: { 'If-Modified-Since': lm } })).status).toBe(304);
  });
});

describe('throttle', () => {
  const put = (body: unknown) => api('PUT', '/api/settings', JSON.stringify(body));

  it('rejects invalid settings', async () => {
    expect((await put({ throttle: { perMinute: 0 } })).status).toBe(400);
    expect((await put({ throttle: { perMinute: 1.5 } })).status).toBe(400);
    expect((await put({ throttle: { enabled: 'yes' } })).status).toBe(400);
    expect((await put({ keepVersions: -1 })).status).toBe(400);
  });

  it('is off by default, then limits requests per minute when on', async () => {
    for (let i = 0; i < 5; i++) expect((await fetch(`${S}/about/`)).status).toBe(200);
    expect((await put({ throttle: { enabled: true, perMinute: 3 } })).status).toBe(200);
    const codes: number[] = [];
    let retry = '';
    for (let i = 0; i < 5; i++) {
      const r = await fetch(`${S}/about/`);
      codes.push(r.status);
      if (r.status === 429) retry = r.headers.get('retry-after')!;
    }
    expect(codes).toEqual([200, 200, 200, 429, 429]);
    expect(Number(retry)).toBeGreaterThan(0);
    expect((await api('GET', '/api/files')).status).toBe(200); // admin is never throttled
    expect((await put({ throttle: { enabled: false } })).status).toBe(200);
    expect((await fetch(`${S}/about/`)).status).toBe(200);
    expect((await (await api('GET', '/api/settings')).json()).throttle).toEqual({ enabled: false, perMinute: 3 });
  });
});

describe('versions', () => {
  const upload = (files: Record<string, string>) => api('POST', '/api/extract?path=', makeZip(files));
  const versions = async () => (await (await api('GET', '/api/versions')).json()).versions as { id: string; reason: string }[];
  const site = (f: string) => readFileSync(path.join(siteDir, f), 'utf8');

  it('saves the old site on upload and keeps only N', async () => {
    await api('PUT', '/api/settings', JSON.stringify({ keepVersions: 2 }));
    await upload({ 'v.txt': 'one' });
    await upload({ 'v.txt': 'two' });
    await upload({ 'v.txt': 'three' });
    await upload({ 'v.txt': 'four', 'extra.txt': 'x' });
    const list = await versions();
    expect(list).toHaveLength(2); // pruned to the newest 2
    expect(list.every((v) => v.reason === 'upload')).toBe(true);
    expect(site('v.txt')).toBe('four');
  });

  it('restores a version, and the restore can itself be undone', async () => {
    // newest saved version = the site as it was before the last upload
    const [prev] = await versions();
    expect((await api('POST', `/api/versions/restore?id=${prev.id}`)).status).toBe(200);
    expect(site('v.txt')).toBe('three');
    expect(existsSync(path.join(siteDir, 'extra.txt'))).toBe(false);
    const after = await versions();
    expect(after).toHaveLength(2);
    expect(after[0].reason).toBe('restore');
    expect((await api('POST', `/api/versions/restore?id=${after[0].id}`)).status).toBe(200);
    expect(site('v.txt')).toBe('four');
    expect(existsSync(path.join(siteDir, 'extra.txt'))).toBe(true);
    // swapped-out content is deleted, nothing hidden is left behind
    await new Promise((r) => setTimeout(r, 200));
    expect(readdirSync(siteDir).filter((n) => n.startsWith('.sctmp-') && n !== '.sctmp-abc')).toEqual([]);
  });

  it('serves restored files fresh even for a browser that cached the other version', async () => {
    await api('PUT', '/api/settings', JSON.stringify({ keepVersions: 3 }));
    const fixed = new Date(0); // reproducible builds: every version has the same file dates
    await api('POST', '/api/extract?path=', await makeTgz({ 'page.html': 'version A' }, fixed));
    const a = await fetch(`${S}/page.html`);
    const lm = a.headers.get('last-modified')!;
    const etag = a.headers.get('etag')!;
    expect(await a.text()).toBe('version A');
    await api('POST', '/api/extract?path=', await makeTgz({ 'page.html': 'version B' }, fixed));
    const [before] = await versions(); // site as it was with version A
    const b = await fetch(`${S}/page.html`, { headers: { 'If-Modified-Since': lm, 'If-None-Match': etag } });
    expect(b.status).toBe(200);
    expect(await b.text()).toBe('version B');
    await api('POST', `/api/versions/restore?id=${before.id}`);
    const dateOnly = await fetch(`${S}/page.html`, { headers: { 'If-Modified-Since': lm } });
    expect(dateOnly.status).toBe(200); // changed seconds ago: never a date-only 304
    const again = await fetch(`${S}/page.html`, { headers: { 'If-Modified-Since': b.headers.get('last-modified')!, 'If-None-Match': b.headers.get('etag')! } });
    expect(again.status).toBe(200);
    expect(await again.text()).toBe('version A');
  });

  it('notes the uploaded file name and sizes with each version', async () => {
    await api('PUT', '/api/settings', JSON.stringify({ keepVersions: 5 }));
    await upload({ 'n.txt': 'before' });
    const zip = makeZip({ 'n.txt': 'after', 'm.txt': 'more' });
    const r = await api('POST', `/api/extract?path=&name=${q('/evil/dir\\my site.zip')}&size=${zip.length}`, zip);
    expect(r.status).toBe(200);
    const all = (await (await api('GET', '/api/versions')).json()).versions;
    expect(all[0]).toMatchObject({ reason: 'upload', file: 'my site.zip', archiveSize: zip.length, siteBytes: 6, files: 1 });
    expect(all[0].size).toBeGreaterThan(0);
  });

  it('refuses an upload whose size differs from what the browser announced', async () => {
    const zip = makeZip({ 'cut.txt': 'x' });
    const before = await versions();
    const r = await api('POST', `/api/extract?path=&name=cut.zip&size=${zip.length + 100}`, zip);
    expect(r.status).toBe(400);
    expect((await r.json()).error).toMatch(/incomplete: received \d+ of \d+ bytes/);
    expect(existsSync(path.join(siteDir, 'cut.txt'))).toBe(false);
    expect(await versions()).toEqual(before);
  });

  it('does not save a version when the upload fails', async () => {
    const before = await versions();
    expect((await api('POST', '/api/extract?path=', 'not an archive')).status).toBe(422);
    expect(await versions()).toEqual(before);
  });

  it('refuses bad or unknown ids', async () => {
    expect((await api('POST', `/api/versions/restore?id=${q('../../etc/passwd')}`)).status).toBe(400);
    expect((await api('POST', '/api/versions/restore?id=')).status).toBe(400);
    expect((await api('POST', '/api/versions/restore?id=1234567890123-upload')).status).toBe(404);
  });

  it('keeps nothing when set to 0, and prunes when lowered', async () => {
    await api('PUT', '/api/settings', JSON.stringify({ keepVersions: 1 }));
    expect(await versions()).toHaveLength(1);
    await api('PUT', '/api/settings', JSON.stringify({ keepVersions: 0 }));
    expect(await versions()).toHaveLength(0);
    await upload({ 'v.txt': 'five' });
    expect(await versions()).toHaveLength(0);
    expect(site('v.txt')).toBe('five');
  });
});

describe('startup', () => {
  it('refuses the public example password', () => {
    const example = readFileSync(path.resolve(import.meta.dirname, '../.env.example'), 'utf8').match(/^ADMIN_PASSWORD=(.*)$/m)![1];
    const r = spawnSync(BIN, [], { env: { ...childEnv, ADMIN_PASSWORD: example }, encoding: 'utf8', timeout: 5000 });
    expect(r.status).toBe(1);
    expect(r.stderr).toContain('example value');
  });
});

describe('lockout (keep last: locks this client)', () => {
  it('locks login and Bearer after repeated failures', async () => {
    let last = 0;
    for (let i = 0; i < 6; i++) {
      last = (await fetch(`${A}/api/login`, { method: 'POST', body: JSON.stringify({ password: 'bad' }) })).status;
    }
    expect(last).toBe(429);
    // even the correct password is refused while locked, via login and Bearer
    expect((await fetch(`${A}/api/login`, { method: 'POST', body: JSON.stringify({ password: PASSWORD }) })).status).toBe(429);
    expect((await api('GET', '/api/files')).status).toBe(401);
  });
});
