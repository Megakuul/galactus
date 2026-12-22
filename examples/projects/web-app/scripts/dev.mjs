// Dev server: compile once, then recompile on every change (tsc --watch)
// and restart the server when its output changes (node --watch). Arguments
// go to the server:  npm run dev -- --host 0.0.0.0 --port 5173
import { spawn, spawnSync } from "node:child_process";

const tsc = "node_modules/.bin/tsc";
if (spawnSync(tsc, ["-p", "."], { stdio: "inherit" }).status !== 0) process.exit(1);

const watch = spawn(tsc, ["-p", ".", "--watch", "--preserveWatchOutput"], {
  stdio: ["ignore", "inherit", "inherit"],
});
const server = spawn(process.execPath, ["--watch", "dist/src/server.js", ...process.argv.slice(2)], {
  stdio: "inherit",
});
const stop = () => {
  watch.kill();
  server.kill();
};
process.on("SIGINT", stop);
process.on("SIGTERM", stop);
server.on("exit", (code) => {
  watch.kill();
  process.exit(code ?? 0);
});
