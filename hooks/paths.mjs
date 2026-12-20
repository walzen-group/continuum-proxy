// paths.mjs: the path check of a pi session's file tools, from v1's omp extension (projects/omp-harness), with the
// lists read from the session's sandbox.json, the file continuumd writes from [sandbox] in config/continuum.toml for
// Claude Code's --settings (spec/files.md, CV2-092). continuum-sandbox runs the whole pi process in bubblewrap and has
// to leave pi its own login and folder; pi's read, write and edit run inside that process, so this check refuses
// them there, and names the path. It sits in pod/ because pi, agy and vibe share it (RFC #127); a harness passes
// its own folder as `own` and its name as `harness`, and without them the check is pi's (RFC #125 Phase 2).
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

/** The lists of one session: the read list, the folders inside it that stay readable, the write list and the paths
 * only continuumd writes. `own` is the harness's own folder, writable for the harness in the sandbox and closed to
 * the session's tools. */
export function lists(folder = process.cwd(), home = os.homedir(), own = path.join(home, ".pi")) {
  const file = path.join(folder, "sandbox.json");
  // Direct sessions may have only the kernel policy, without Claude settings.
  // Bubblewrap enforces the mounts in both cases.
  const fsBlock = fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, "utf8"))?.sandbox?.filesystem ?? {} : {};
  return {
    denyRead: [...(fsBlock.denyRead ?? []), own],
    // Claude Code's allowRead: folders inside the read list, such as agy's transcripts, that a session reads.
    allowRead: fsBlock.allowRead ?? [],
    allowWrite: fsBlock.allowWrite ?? [folder, process.cwd()],
    // The harness's own folder is writable for it in the sandbox, and stays closed to the session's tools.
    denyWrite: [...(fsBlock.denyWrite ?? []), own],
    own,
  };
}

/** Whether `p` is `entry` or inside it; a `*` in the entry stands for one folder name, as config/continuum.toml says. */
export function under(p, entry) {
  const parts = path.resolve(p).split("/");
  const want = path.resolve(entry).split("/");
  if (parts.length < want.length) return false;
  return want.every((name, i) => name === "*" || name === parts[i]);
}

const WRITERS = new Set(["write", "edit", "ast_edit", "notebook"]);

export const expand = (p, home) => p.replace(/^~(?=\/|$)/, home).replace(/\$\{HOME\}|\$HOME\b/g, home);

/** The path arguments of a tool call. */
function pathsOf(input = {}) {
  return Object.entries(input)
    .filter(([key]) => /path|file|dir/i.test(key))
    .flatMap(([, value]) => (Array.isArray(value) ? value : [value]))
    .filter((value) => typeof value === "string" && value.trim() && !/^[a-z][a-z0-9+.-]*:/i.test(value.trim()));
}

/** The words of a shell command that look like paths. */
export const wordsOf = (command) => (String(command).match(/(?:~|\$\{?HOME\}?)?[\w.@*-]*\/[\w.@\/*-]*/g) || []);

// A relative path can point into a different checkout when the agent starts in a project.
// Require an absolute path, ~/..., a tool scheme or a URL.
const PATH_TOOLS = new Set(["read", "write", "edit"]);
const SCHEME = /^[a-z][a-z0-9+.-]*:/i;

/** The refusal of a relative path on pi's read, write or edit, or "". */
export function relativeRefusal(toolName, input = {}, folder = process.cwd(), home = os.homedir(), harness = "pi", called = toolName) {
  if (!PATH_TOOLS.has(toolName)) return "";
  const p = input?.path ?? input?.file_path;
  if (typeof p !== "string" || !p.trim()) return "";
  const v = p.trim().replace(/^@/, "");
  if (path.isAbsolute(v) || v === "~" || v.startsWith("~/") || SCHEME.test(v)) return "";
  return `${harness} would resolve the relative path "${p}" against this session's folder, ${folder}, so ${called} didn't run. `
    + `read, write and edit take absolute paths here, as Claude Code's tools do. The paths in your role are below the home: `
    + `use ${path.join(home, v)}, or the absolute path of the file you mean.`;
}

/** The sentence that refuses a tool call, or "" when it may go on. `harness` names the program in the sentence and
 * `called` the tool's own name, so a tool hears its own words. */
export function refusal(toolName, input, options = {}) {
  const {
    folder = process.cwd(),
    home = os.homedir(),
    own = path.join(home, ".pi"),
    harness = "pi",
    called = toolName,
  } = options;
  const list = options.list ?? lists(folder, home, own);
  const relative = relativeRefusal(toolName, input, folder, home, harness, called);
  if (relative) return relative;
  const at = (p) => path.resolve(folder, expand(p.trim(), home));
  const closed = (p) =>
    !(list.allowRead ?? []).some((entry) => under(p, entry)) && list.denyRead.find((entry) => under(p, entry));
  if (toolName === "bash") {
    for (const word of wordsOf(input?.command)) {
      const p = at(word);
      const hit = closed(p) || (under(p, own) && own);
      if (hit) {
        return `This command names ${hit}, which a session's commands can't open (spec/files.md, What a session can't read), so ${harness} didn't run it. Leave that path out of the command.`;
      }
    }
    return "";
  }
  for (const raw of pathsOf(input)) {
    const p = at(raw);
    const hit = closed(p);
    if (hit) {
      return `${p} is on the read list of the sandbox (${hit}), so ${called} didn't open it. A session can't read logins, secrets or a sealed file (spec/files.md, What a session can't read).`;
    }
    if (!WRITERS.has(toolName)) continue;
    const kept = list.denyWrite.find((entry) => under(p, entry));
    if (kept || !list.allowWrite.some((entry) => under(p, entry))) {
      return `${p} is outside what a session writes, so ${called} didn't change it. A session writes under ${list.allowWrite.join(" and ")}; another repository changes in a clone of it under state/worktrees/ (spec/files.md, Where a session can write).`;
    }
  }
  return "";
}
