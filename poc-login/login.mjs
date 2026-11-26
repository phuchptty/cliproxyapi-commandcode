import { randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { existsSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { resolve } from 'node:path';

const studio = 'https://commandcode.ai';
const output = resolve('auth.json');
const state = randomBytes(32).toString('base64url');
const maxCallbackBytes = 10_000;

function reply(response, status, message) {
  response.writeHead(status, {
    'Cache-Control': 'no-store',
    'Content-Type': 'text/plain; charset=utf-8',
    'Referrer-Policy': 'no-referrer',
  });
  response.end(`${message}\n`);
}

async function readCallback(request) {
  const type = request.headers['content-type']?.split(';')[0].trim().toLowerCase();
  if (type !== 'application/x-www-form-urlencoded' && type !== 'application/json') {
    return { status: 415, message: 'Unsupported callback content type.' };
  }
  if (Number(request.headers['content-length']) > maxCallbackBytes) {
    return { status: 413, message: 'Callback is too large.' };
  }
  const chunks = [];
  let size = 0;
  for await (const chunk of request) {
    size += chunk.length;
    if (size > maxCallbackBytes) {
      return { status: 413, message: 'Callback is too large.' };
    }
    chunks.push(chunk);
  }
  const body = Buffer.concat(chunks).toString('utf8');
  if (type === 'application/x-www-form-urlencoded') {
    return { fields: Object.fromEntries(new URLSearchParams(body)) };
  }
  try {
    return { fields: JSON.parse(body), legacy: true };
  } catch {
    return { status: 400, message: 'Invalid JSON callback.' };
  }
}

async function login() {
  if (existsSync(output)) {
    throw new Error(`${output} already exists. Run this client from a directory without an auth.json.`);
  }

  const result = Promise.withResolvers();
  let saved = false;
  let finished = false;
  let loginTimer;
  let landingTimer;

  function finish(error) {
    finished = true;
    result.resolve({ error });
  }

  const server = createServer(async (request, response) => {
    const [path, query] = (request.url ?? '').split('?', 2);
    if (request.method === 'GET' && path === '/callback/complete' && saved) {
      if (new URLSearchParams(query).get('state') !== state) {
        return reply(response, 403, 'Invalid login state.');
      }
      response.once('finish', () => finish());
      return reply(response, 200, 'Signed in. Return to your terminal.');
    }
    if (path !== '/callback') return reply(response, 404, 'Not found.');

    if (request.headers.origin === studio) {
      response.setHeader('Access-Control-Allow-Origin', studio);
      response.setHeader('Access-Control-Allow-Methods', 'POST, OPTIONS');
      response.setHeader('Access-Control-Allow-Headers', 'Content-Type');
      response.setHeader('Access-Control-Allow-Private-Network', 'true');
    }
    if (request.method === 'OPTIONS') {
      response.writeHead(204).end();
      return;
    }
    if (request.method !== 'POST') return reply(response, 405, 'Use POST.');

    let callback;
    try {
      callback = await readCallback(request);
    } catch {
      return reply(response, 400, 'Could not read the callback.');
    }
    if (callback.status) return reply(response, callback.status, callback.message);
    const fields = callback.fields;
    if (fields?.state !== state) return reply(response, 403, 'Invalid login state.');
    if (saved || finished) return reply(response, 409, 'This login has ended.');

    if (typeof fields.error === 'string' && fields.error) {
      finished = true;
      const message = fields.error === 'access_denied'
        ? 'Sign-in was denied.'
        : 'Studio reported a sign-in error.';
      response.once('finish', () => finish(new Error(message)));
      return reply(response, 200, message);
    }

    const credentialFields = ['apiKey', 'userId', 'userName', 'keyName'];
    if (!credentialFields.every((key) => typeof fields[key] === 'string' && fields[key].length > 0)) {
      return reply(response, 400, 'Missing login credentials.');
    }

    const credentials = Object.fromEntries(credentialFields.map((key) => [key, fields[key]]));
    credentials.authenticatedAt = new Date().toISOString();
    try {
      writeFileSync(output, `${JSON.stringify(credentials, null, 2)}\n`, { flag: 'wx', mode: 0o600 });
    } catch (error) {
      finished = true;
      response.once('finish', () => finish(error));
      return reply(response, 500, 'Could not save auth.json. Check the terminal.');
    }
    saved = true;
    clearTimeout(loginTimer);
    if (callback.legacy) {
      response.once('finish', () => finish());
      response.writeHead(200, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
      response.end(JSON.stringify({ success: true }));
      return;
    }
    landingTimer = setTimeout(() => finish(), 10_000);
    response.writeHead(303, {
      Location: `/callback/complete?state=${encodeURIComponent(state)}`,
      'Cache-Control': 'no-store',
    }).end();
  });

  try {
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    const url = new URL('/studio/auth/cli', studio);
    url.searchParams.set('callback', `http://127.0.0.1:${server.address().port}/callback`);
    url.searchParams.set('state', state);
    url.searchParams.set('mode', 'redirect');
    console.log(`Open this URL in a browser on this computer to sign in:\n${url}`);
    loginTimer = setTimeout(() => finish(new Error('Sign-in timed out.')), 300_000);
    const { error } = await result.promise;
    if (error) throw error;
    console.log(`Saved ${output}`);
  } finally {
    clearTimeout(loginTimer);
    clearTimeout(landingTimer);
    server.close();
    server.closeAllConnections();
  }
}

try {
  await login();
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
