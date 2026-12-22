import { test } from "node:test";
import assert from "node:assert/strict";
import type { AddressInfo } from "node:net";
import { createApp } from "../src/server.js";

test("serves the page, the client and the API", async (t) => {
  const server = createApp();
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const base = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;

  assert.equal((await fetch(`${base}/health`)).status, 200);

  const page = await fetch(`${base}/`);
  assert.equal(page.status, 200);
  assert.match(await page.text(), /Shared counter/);

  const client = await fetch(`${base}/app/app.js`);
  assert.equal(client.status, 200, "compiled client is served");

  const post = (step: unknown) =>
    fetch(`${base}/api/counter`, { method: "POST", body: JSON.stringify({ step }) });
  assert.deepEqual(await (await post(3)).json(), { value: 3 });
  assert.equal((await post(1000)).status, 400);
  assert.equal((await fetch(`${base}/api/counter`, { method: "POST", body: "{" })).status, 400);
  assert.deepEqual(await (await fetch(`${base}/api/counter`)).json(), { value: 3 });

  assert.equal((await fetch(`${base}/../package.json`)).status, 404);
});
