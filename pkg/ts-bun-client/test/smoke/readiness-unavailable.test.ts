import { test, expect } from "bun:test";
import { withTempHome } from "../internal/tempHome.js";
import { homeStore, openClient, runHelper } from "../internal/helper.js";

// b.xdb: a version mismatch or failed probe leaves readiness_unavailable absent.
test("readiness_unavailable: current pending Start, omission and mixed batches", async () => {
  await withTempHome(async (home) => {
    const store = homeStore(home);
    const cases = ["mismatch", "failed", "unavailable", "resume-goal", "watched", "resume-watched", "prompt", "absent", "legacy-resume", "waiting"] as const;
    for (const [i, mode] of cases.entries()) {
      runHelper("seed-spawn", {
        store, id: mode, agent: "codex", state: mode === "waiting" ? "waiting" : "pending",
        "writer-pid": String(process.pid), ...(i === 0 ? { "create-store": true as const } : {}),
        ...(mode.includes("resume") || mode === "waiting" ? { "session-id": "resumed-session" } : {}),
        ...(mode === "absent" || mode === "legacy-resume" ? {} : { "readiness-fixture": mode === "waiting" ? "resume-goal" : mode }),
      });
    }
    using client = await openClient(store);
    const check = (row: { state: string; readiness_unavailable?: string }, mode: string) => {
      expect(row.state).toBe(mode === "waiting" ? "waiting" : "pending");
      if (mode === "resume-goal") expect(row.readiness_unavailable).toBe("resume_goal");
      else if (mode === "unavailable") expect(row.readiness_unavailable).toBe("executable_unavailable");
      else expect(Object.hasOwn(row, "readiness_unavailable")).toBe(false);
    };
    for (const mode of cases) {
      check(await client.status({ instance_id: mode }), mode);
      check(await client.get({ instance_id: mode }), mode);
    }
    const list = await client.list({});
    expect(list.spawns.length).toBe(cases.length);
    for (const row of list.spawns) {
      expect(row.state).toBe(row.instance_id === "waiting" ? "waiting" : "pending");
      expect(Object.hasOwn(row, "readiness_unavailable")).toBe(false);
      check(await client.get({ instance_id: row.instance_id }), row.instance_id);
    }
    const ids = [...cases].reverse();
    const many = await client.getMany({ instance_ids: [...ids, "no-record-id"] });
    expect(many.spawns.map(row => row.instance_id)).toEqual(ids);
    expect(many.not_found).toEqual(["no-record-id"]);
    for (const row of many.spawns) check(row, row.instance_id);
  });
}, 15_000);
