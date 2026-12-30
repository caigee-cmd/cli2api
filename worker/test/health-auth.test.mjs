import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";

const daemon = await readFile(new URL("../src/daemon.mjs", import.meta.url), "utf8");

test("worker authenticates before returning health details", () => {
  const healthRoute = daemon.indexOf('if (url.pathname === "/health")');
  const authGuard = daemon.indexOf("if (!authOK(req))");

  assert.ok(healthRoute >= 0, "worker health route must exist");
  assert.ok(authGuard >= 0, "worker admin authentication guard must exist");
  assert.ok(authGuard < healthRoute, "worker health must pass through API-key authentication");
});
