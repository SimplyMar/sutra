import test from "node:test";
import assert from "node:assert/strict";
import { buildSync } from "esbuild";
import { createRequire } from "node:module";
import vm from "node:vm";

// Exercise the real query caches with only the visual toast sink replaced.
const bundled = buildSync({
  stdin: {
    contents: 'export { queryClient } from "./src/app/provider/QueryProvider.tsx"; export { ApiError } from "./src/services/api.ts";',
    resolveDir: new URL("..", import.meta.url).pathname,
    loader: "tsx",
  },
  bundle: true, packages: "external", platform: "node", format: "cjs",
  define: { "import.meta.env.BASE_URL": '"/"' }, write: false,
}).outputFiles[0].text;
const require = createRequire(import.meta.url);
const events = [];
const module = { exports: {} };
vm.runInThisContext(`(function(require, module, exports) { ${bundled}\n})`)(
  (name) => name === "sonner" ? { toast: {
    error: (...args) => events.push(["error", ...args]),
    dismiss: (...args) => events.push(["dismiss", ...args]),
  } } : require(name), module, module.exports,
);
const { queryClient, ApiError } = module.exports;
const network = () => new ApiError(0, { code: "NETWORK", message: "offline" });
const query = (key, fn, meta) => queryClient.fetchQuery({ queryKey: [key], queryFn: fn, retry: false, meta });
const mutation = (fn) => queryClient.getMutationCache().build(queryClient, { mutationFn: fn }).execute();

test("connection errors share one persistent notification until a successful query or mutation", async () => {
  events.length = 0;
  await assert.rejects(query("poll-1", () => Promise.reject(network())));
  await assert.rejects(query("poll-2", () => Promise.reject(network())));
  assert.equal(events.length, 2);
  const id = events[0][2].id;
  assert.ok(id);
  for (const event of events) {
    assert.equal(event[0], "error");
    assert.equal(event[2].id, id);
    assert.equal(event[2].duration, Infinity);
  }
  await query("recovered", () => Promise.resolve("ok"));
  assert.deepEqual(events.at(-1), ["dismiss", id]);
  await assert.rejects(query("poll-3", () => Promise.reject(network())));
  await mutation(() => Promise.resolve("ok"));
  assert.deepEqual(events.at(-1), ["dismiss", id]);
});

test("failed actions have independent notifications that background success does not dismiss", async () => {
  events.length = 0;
  await assert.rejects(mutation(() => Promise.reject(network())));
  await assert.rejects(mutation(() => Promise.reject(network())));
  assert.deepEqual(events, [["error", "offline"], ["error", "offline"]]);
  await query("background-success", () => Promise.resolve("ok"));
  assert.equal(events[2][0], "dismiss");
  assert.ok(events[2][1]);
  assert.deepEqual(events.slice(0, 2), [["error", "offline"], ["error", "offline"]]);
  await assert.rejects(mutation(() => Promise.reject(new ApiError(401, {}))));
  assert.equal(events.length, 3);
});

test("silent errors and unauthorized errors stay quiet; other errors remain distinct", async () => {
  events.length = 0;
  await assert.rejects(query("silent", () => Promise.reject(network()), { silentError: true }));
  await assert.rejects(query("unauthorized", () => Promise.reject(new ApiError(401, {}))));
  assert.deepEqual(events, []);
  await assert.rejects(mutation(() => Promise.reject(new ApiError(403, { message: "forbidden" }))));
  await assert.rejects(mutation(() => Promise.reject(new ApiError(403, { message: "forbidden" }))));
  assert.deepEqual(events, [["error", "forbidden"], ["error", "forbidden"]]);
});
