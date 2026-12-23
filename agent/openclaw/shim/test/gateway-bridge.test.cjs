"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const http = require("node:http");
const path = require("node:path");
const { spawn, spawnSync } = require("node:child_process");

const bridge = path.join(__dirname, "../lib/gateway-bridge.mjs");

for (const port of ["0", "65536", "-1", "1.5", "1e3", " 18789", "127.0.0.1:1234", "999999999999999999999"]) {
  test(`rejects invalid gateway port ${JSON.stringify(port)} before dialing`, () => {
    const result = spawnSync(process.execPath, [bridge, "abort", "--session", "test"], {
      env: { ...process.env, OPENCLAW_GATEWAY_PORT: port }, encoding: "utf8", timeout: 5000,
    });
    assert.equal(result.status, 2);
    assert.match(result.stderr, /OPENCLAW_GATEWAY_PORT must be an integer from 1 to 65535/);
  });
}

test("connects to configured IPv4 loopback port and requests the gateway path", { timeout: 15000 }, async (t) => {
  const server = http.createServer();
  t.after(() => server.close());
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const upgraded = new Promise((resolve) => server.once("upgrade", (request, socket) => {
    resolve({ url: request.url, remoteAddress: socket.remoteAddress });
    socket.end("HTTP/1.1 401 Unauthorized\r\nConnection: close\r\n\r\n");
  }));
  const child = spawn(process.execPath, [bridge, "reset", "--session", "test"], {
    env: { ...process.env, OPENCLAW_GATEWAY_PORT: String(server.address().port) },
    stdio: ["ignore", "ignore", "pipe"],
  });
  t.after(() => child.kill());
  const exited = new Promise((resolve) => child.once("exit", resolve));
  const request = await upgraded;
  assert.equal(request.remoteAddress, "127.0.0.1");
  assert.equal(new URL(request.url, "http://127.0.0.1").pathname, "/gateway");
  child.kill(); // No real gateway is present to finish the handshake.
  await exited;
});
