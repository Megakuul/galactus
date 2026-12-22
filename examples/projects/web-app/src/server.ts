// HTTP server: static files from public/, the compiled client from
// dist/src/client/, and a JSON API. No framework: node:http is enough here.
//
//   node dist/src/server.js [--host 0.0.0.0] [--port 5173]

import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { readFile } from "node:fs/promises";
import { extname, join, normalize } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import { Counter } from "./counter.js";

// dist/src/server.js -> the project (or package) root.
const root = fileURLToPath(new URL("../../", import.meta.url));

const types: Record<string, string> = {
  ".html": "text/html; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".svg": "image/svg+xml",
};

function json(res: ServerResponse, status: number, body: unknown): void {
  res.writeHead(status, { "content-type": "application/json" });
  res.end(JSON.stringify(body));
}

async function readBody(req: IncomingMessage, limit = 1024): Promise<string> {
  let body = "";
  for await (const chunk of req) {
    body += chunk;
    if (body.length > limit) throw new RangeError("body too large");
  }
  return body;
}

async function serveFile(res: ServerResponse, dir: string, rel: string): Promise<void> {
  const path = normalize(join(dir, rel));
  if (!path.startsWith(dir)) {
    res.writeHead(404).end();
    return;
  }
  try {
    const data = await readFile(path);
    res.writeHead(200, { "content-type": types[extname(path)] ?? "application/octet-stream" });
    res.end(data);
  } catch {
    res.writeHead(404).end("not found\n");
  }
}

export function createApp(counter = new Counter()): Server {
  const publicDir = join(root, "public");
  const clientDir = join(root, "dist", "src", "client");
  return createServer(async (req, res) => {
    const url = new URL(req.url ?? "/", "http://localhost");
    try {
      if (url.pathname === "/health") return json(res, 200, { status: "ok" });
      if (url.pathname === "/api/counter") {
        if (req.method === "GET") return json(res, 200, { value: counter.value });
        if (req.method === "POST") {
          const { step } = JSON.parse(await readBody(req)) as { step?: unknown };
          return json(res, 200, { value: counter.add(Number(step)) });
        }
        return json(res, 405, { error: "GET or POST" });
      }
      if (url.pathname.startsWith("/app/")) return serveFile(res, clientDir, url.pathname.slice(5));
      return serveFile(res, publicDir, url.pathname === "/" ? "index.html" : url.pathname);
    } catch (e) {
      const status = e instanceof RangeError || e instanceof SyntaxError ? 400 : 500;
      return json(res, status, { error: e instanceof Error ? e.message : String(e) });
    }
  });
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const { values } = parseArgs({
    options: {
      host: { type: "string", default: process.env.HOST ?? "127.0.0.1" },
      port: { type: "string", default: process.env.PORT ?? "5173" },
    },
  });
  const server = createApp();
  server.listen(Number(values.port), values.host, () => {
    console.log(`web-app listening on http://${values.host}:${values.port}/`);
  });
  for (const sig of ["SIGINT", "SIGTERM"] as const) process.on(sig, () => server.close(() => process.exit(0)));
}
