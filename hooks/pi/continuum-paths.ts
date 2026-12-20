// @ts-nocheck
// continuum-paths.ts: the pi extension that pod/bin/harness loads for every pi session (RFC #125). Before a tool call
// runs it asks paths.mjs whether the call names a path of the sandbox's read list, writes outside the write list, or
// touches pi's own folder ~/.pi, and refuses the call with the sentence paths.mjs gives (spec/files.md). The lists
// come from the session's sandbox.json, read once at the start. continuum-sandbox shows pi its login,
// ~/.pi/agent/auth.json, and pi's tools run inside pi's process, so this check closes the login to them.
// paths.mjs is in pod/, shared by pi, agy and vibe (RFC #127).
import os from "node:os";
import path from "node:path";
import { lists, refusal } from "../paths.mjs";

/** The extension. `deps` is for tests: {folder, home} in place of the session's folder and the home. */
export default function continuumPaths(pi, deps = {}) {
  const folder = deps.folder || os.homedir();
  const home = deps.home || os.homedir();
  const own = path.join(home, ".pi");
  const list = lists(folder, home, own);
  pi.on("tool_call", async (event) => {
    // pi's powershell tool runs a command as bash does, so its command gets bash's check.
    const tool = event.toolName === "powershell" ? "bash" : event.toolName;
    const reason = refusal(tool, event.input, { folder, home, own, list, harness: "pi", called: event.toolName });
    if (reason) return { block: true, reason };
  });
}
