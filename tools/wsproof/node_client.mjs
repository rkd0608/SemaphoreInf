// Browser-carrier checks with Node's built-in (undici) WebSocket client.
const [GW, PAGE] = process.argv.slice(2);
const grant = async () => (await fetch(`http://localhost:${PAGE}/grant`)).text();
function attempt(init) {
  return new Promise((resolve) => {
    const ws = new WebSocket(`ws://127.0.0.1:${GW}/v1/apps/echo/sessions`, init);
    ws.binaryType = "arraybuffer";
    ws.onopen = () => {
      const payload = new Uint8Array([0, 255, 1, 254]);
      ws.onmessage = (e) => {
        const got = new Uint8Array(e.data);
        const ok = got.length === 4 && got.every((v, i) => v === payload[i]);
        ws.onclose = (c) => resolve({ opened: true, protocol: ws.protocol, echo_ok: ok, close: { code: c.code, reason: c.reason } });
        ws.close(4007, "node-bye");
      };
      ws.send(payload);
    };
    ws.onclose = (c) => resolve({ opened: false, close: { code: c.code } });
  });
}
const results = { client: `node ${process.version} WebSocket` };
results.allowed_origin = await attempt({ protocols: ["sema-grant." + await grant(), "chat.v2"], headers: { Origin: `http://localhost:${PAGE}` } });
results.no_origin = await attempt({ protocols: ["sema-grant." + await grant(), "chat.v2"] });
console.log(JSON.stringify(results, null, 2));
