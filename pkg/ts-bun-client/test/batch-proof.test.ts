import { expect, test } from "bun:test";

// b.hb2: inspect the published type's literals so the red run fails by assertion,
// rather than failing compilation by assigning a value absent from the old union.
test("batch proof is listed in the public ProvenGoneHow union", async () => {
  const source = await Bun.file(new URL("../src/types.ts", import.meta.url)).text();
  const union = source.match(/export type ProvenGoneHow\s*=([^;]+);/s)?.[1] ?? "";
  const values = [...union.matchAll(/"([^"]+)"/g)].map((match) => match[1]);
  expect(values).toContain("tool_batch_end");
});
