// continuum-hooks.mjs: the hook command that .vibe/hooks.toml registers for every Vibe session (RFC #127). Vibe 3.2.0
// runs it as `node continuum-hooks.mjs <point> <folder> <work>` with the point's JSON on stdin
// (mistralai_vibe_local_harness/vibe/_foreign_hooks.py). The wrapper translates that input to Claude Code's hook
// input, runs the hooks continuumd wrote into vibe-hooks.json, and translates the answers back:
//
//   pre_tool    -> PreToolUse                       deny -> {decision: "deny", reason}
//   post_tool   -> PostToolUse                      append a pending lookup reminder as additional_context
//   pre_agent   -> SessionStart (a new session,     block -> {decision: "deny", reason}
//                  and again after a compaction)
//                  and UserPromptSubmit             context -> {hook_specific_output: {additional_context}}
//   post_agent  -> Stop                             a block is logged on stderr; {} goes back
//
// Before PreToolUse runs a hook, the path check refuses a call that names the sandbox's read list, a write outside the
// write list or under Vibe's own folder ~/.vibe, and a command that names a path under ~/.vibe, as pod/agy's wrapper
// refuses agy's tools ~/.gemini: vibe-acp's process may open its sign-in, and its tools may not. pre_tool runs for a
// subagent's calls too, so the check covers them. A broken check refuses the call (fail closed).
//
// Vibe's post_agent can't keep a turn going the way Claude Code's Stop block does (RFC #127, Planned Change 4): a
// "deny" there asks Vibe to revise the turn. So a Stop hook's block is written to stderr and the turn ends as it is.
// Vibe has no session-start point, so the first pre_agent of a session id runs the SessionStart hooks with source
// "startup". Vibe has no compaction point either, so a pre_agent that finds a higher compaction_count in the session's
// current checkpoint runs them again with source "compact" (RFC #127, Planned Change 4), as Claude Code does after it
// compacts. The work folder's vibe-hook-state.json remembers the session id and its compaction count. A subagent's
// pre_agent and post_agent run no hook.
//
// Cost: one node process per Vibe hook point. It starts only the matching hook commands, as Claude Code does.
import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { lists, refusal } from "../paths.mjs";

export const HOOKS_FILE = "vibe-hooks.json";

// The work folder's record of Vibe's root session, which continuumd reads to find the session's transcript.
export const CONVERSATION = "vibe-conversation.json";

// The work folder's record of the session id whose SessionStart hooks ran, and its compaction count then.
export const STATE_FILE = "vibe-hook-state.json";

// Vibe's tool name -> the name Claude Code's hooks match on. A hook gets the qualified name (file_system.read_file);
// the leaf names are the ones a model calls, and Vibe's older tools (search_replace, grep, glob) have only a leaf.
export const TOOL_NAMES = {
  "file_system.bash": "Bash",
  bash: "Bash",
  "process.start": "Bash",
  process_start: "Bash",
  "file_system.read_file": "Read",
  read_file: "Read",
  "file_system.bash_log_file": "Read",
  bash_log_file: "Read",
  "file_system.write_file": "Write",
  write_file: "Write",
  "file_system.edit": "Edit",
  edit: "Edit",
  search_replace: "Edit",
  grep: "Grep",
  glob: "Glob",
  "agents.spawn": "Agent",
  "subagent.spawn": "Agent",
  task: "Agent",
  "skill.read": "Skill",
  skill: "Skill",
};

/** The Claude Code tool name of a Vibe tool call. */
export const claudeTool = (name) => TOOL_NAMES[name] || name;

/** A command argument as one string: process.start may take its argv as a list. */
const commandOf = (args) => (Array.isArray(args.command) ? args.command.join(" ") : String(args.command ?? ""));

/** Vibe's tool arguments in the shape Claude Code's hooks read. _foreign_hooks.py already renames read_file's and
 * write_file's path to file_path; file_system.edit may carry path. */
export function claudeInput(name, args = {}) {
  switch (name) {
    case "file_system.read_file":
    case "read_file":
    case "file_system.write_file":
    case "write_file":
    case "file_system.edit":
    case "edit":
    case "search_replace": {
      const { path: p, ...rest } = args;
      return { ...rest, file_path: args.file_path ?? p ?? "" };
    }
    case "file_system.bash":
    case "bash":
    case "process.start":
    case "process_start":
      return { ...args, command: commandOf(args) };
    default:
      return args;
  }
}

// A tilde that names another user (~continuum), or $PWD or $OLDPWD (~+ and ~-), which the check can't resolve; the same
// pattern as pod/agy/continuum-hooks.mjs. A tilde followed by a slash, a space or the end of the command is the home.
const OTHER_USER_TILDE = /(?:^|[\s;&|()=:<>])~(?![\/\s;&|()]|$)/;

/** The tool call's path check, as a Vibe tool name and its arguments, or "" when the call may go on. */
export function pathRefusal(name, args = {}, { folder = process.cwd(), home = os.homedir() } = {}) {
  const own = path.join(home, ".vibe");
  // The lists are read before any branch, so a missing or broken sandbox.json throws for every call and pre_tool
  // refuses it.
  const options = { folder, home, own, harness: "vibe", called: name, list: lists(folder, home, own) };
  switch (name) {
    case "file_system.bash":
    case "bash":
    case "process.start":
    case "process_start": {
      const command = commandOf(args);
      if (OTHER_USER_TILDE.test(command)) {
        return "This command names a path that starts with ~ and a name, or with ~+ or ~-. vibe can't resolve that path, so it didn't run the command. Write the path from ~/ or $HOME instead (spec/files.md, What a session can't read).";
      }
      return refusal("bash", { command }, options);
    }
    case "file_system.read_file":
    case "read_file":
      return refusal("read", { path: args.file_path ?? args.path ?? "" }, options);
    // bash_log_file reads the output log of a command that file_system.bash started; every path-like argument it
    // carries gets the read check.
    case "file_system.bash_log_file":
    case "bash_log_file":
      return refusal("read", args, options);
    case "file_system.write_file":
    case "write_file":
      return refusal("write", { path: args.file_path ?? args.path ?? "" }, options);
    case "file_system.edit":
    case "edit":
    case "search_replace":
      return refusal("edit", { path: args.file_path ?? args.path ?? "" }, options);
    // grep and glob search below a folder that defaults to the session's, and a relative one resolves there as the read
    // list's check resolves it, so they get only that check and not the relative-path refusal of read, write and edit.
    case "grep":
    case "glob": {
      const p = args.path ?? args.file_path ?? args.directory ?? "";
      return p ? refusal("search", { path: p }, options) : "";
    }
    // Any other tool that carries a path-like argument (path, file_path, dir...) still can't open the read list.
    default:
      return refusal("search", args, options);
  }
}

/** The hook groups for each event from the session's vibe-hooks.json, or none. */
export function loadHooks(folder) {
  try {
    return JSON.parse(fs.readFileSync(path.join(folder, HOOKS_FILE), "utf8")).hooks || {};
  } catch {
    return {};
  }
}

/** Claude Code's matcher: none, "" or "*" match everything; otherwise a regex over the whole name. */
export const matches = (matcher, value) => !matcher || matcher === "*" || new RegExp("^(?:" + matcher + ")$").test(value || "");

/** Runs one hook command with the input on stdin; resolves {code, stdout, stderr}. */
export function runCommand(command, input, { cwd, timeoutS = 60, env = process.env } = {}) {
  return new Promise((resolve) => {
    const p = spawn("sh", ["-c", command], { cwd, env: { ...env, CLAUDE_PROJECT_DIR: cwd } });
    let stdout = "", stderr = "", done = false;
    const end = (code) => { if (!done) { done = true; clearTimeout(t); resolve({ code, stdout, stderr }); } };
    const t = setTimeout(() => { p.kill("SIGKILL"); stderr += `\n(hook timed out after ${timeoutS} s)`; end(124); }, timeoutS * 1000);
    p.stdout.on("data", (d) => (stdout += d)); p.stderr.on("data", (d) => (stderr += d));
    p.on("error", (e) => { stderr += String(e); end(127); });
    p.on("close", (code) => end(code ?? 1));
    p.stdin.on("error", () => {}); p.stdin.end(JSON.stringify(input));
  });
}

/** Claude Code's reading of one hook's answer: {block, reason, context, recallReminder}. */
export function readAnswer(event, { code, stdout, stderr }) {
  if (code === 2) return { block: true, reason: stderr.trim() || `${event} hook refused` };
  if (code !== 0) return {};
  const text = stdout.trim(); let j = null;
  if (text.startsWith("{")) try { j = JSON.parse(text); } catch {}
  if (!j) return (event === "UserPromptSubmit" || event === "SessionStart") && text ? { context: text } : {};
  const h = j.hookSpecificOutput || {};
  const out = {};
  if (h.permissionDecision === "deny") { out.block = true; out.reason = h.permissionDecisionReason || j.reason || "refused by a hook"; }
  if (j.decision === "block") { out.block = true; out.reason = j.reason || out.reason || "refused by a hook"; }
  if (j.continue === false) { out.block = true; out.reason = j.stopReason || out.reason || "stopped by a hook"; }
  const ctx = [h.additionalContext, j.systemMessage].filter((x) => typeof x === "string" && x.trim());
  if (ctx.length) out.context = ctx.join("\n");
  if (event === "PreToolUse" && h.recallReminder === RECALL_REMINDER) out.recallReminder = h.recallReminder;
  return out;
}

/** Runs every matching hook of an event at once and merges their answers: one block blocks, contexts join. */
export async function dispatch(hooks, event, matchValue, input, opts) {
  const cmds = (hooks[event] || []).filter((g) => matches(g.matcher, matchValue)).flatMap((g) => g.hooks || []).filter((h) => h.type === "command");
  const answers = await Promise.all(cmds.map((h) => runCommand(h.command, input, { ...opts, timeoutS: h.timeout ?? 60 }).then((r) => readAnswer(event, r))));
  const reasons = answers.filter((a) => a.block).map((a) => a.reason);
  const context = answers.map((a) => a.context).filter(Boolean).join("\n");
  const recallReminder = answers.find((a) => a.recallReminder)?.recallReminder;
  return { block: reasons.length > 0, reason: reasons.join("\n"), context, recallReminder };
}

/** The Claude Code hook input of one Vibe point's input, for the Claude Code event it runs. */
export function claudeHookInput(event, input = {}, folder = process.cwd(), source = "startup") {
  const common = {
    session_id: input.session_id,
    transcript_path: input.transcript_path,
    cwd: input.cwd || folder,
    hook_event_name: event,
  };
  const tool = () => ({
    tool_name: claudeTool(input.tool_name),
    tool_input: claudeInput(input.tool_name, input.tool_input || {}),
    ...(input.tool_call_id ? { tool_use_id: input.tool_call_id } : {}),
  });
  switch (event) {
    case "SessionStart":
      return { ...common, source };
    case "UserPromptSubmit":
      return { ...common, prompt: input.prompt ?? "" };
    case "PreToolUse":
      return { ...common, ...tool(), structured: true };
    case "PostToolUse":
      return {
        ...common,
        ...tool(),
        tool_response: input.tool_output ?? input.tool_output_text ?? input.tool_error ?? {},
        is_error: input.tool_status === "failure",
      };
    case "Stop":
      return { ...common, stop_hook_active: false, last_assistant_message: input.response_text ?? "" };
    default:
      return common;
  }
}

/** Writes text to a file through a temporary file and a rename, so a reader never sees half of it. */
function writeAtomically(file, text) {
  const temporary = `${file}.${process.pid}`;
  fs.writeFileSync(temporary, text);
  fs.renameSync(temporary, file);
}

/**
 * Records the root session that the point's input names in the work folder's vibe-conversation.json, which continuumd
 * reads to find the session's transcript. Every point names it, and a subagent's points name the subagent's session, so
 * only a root session's input (no parent_session_id) writes it, and only when it changed. A failed write leaves the
 * point as it was.
 */
export function recordConversation(work, input = {}) {
  if (!work || input.parent_session_id || (!input.session_id && !input.transcript_path)) return;
  const text = JSON.stringify({ sessionId: input.session_id || "", transcriptPath: input.transcript_path || "" });
  const file = path.join(work, CONVERSATION);
  try {
    if (fs.readFileSync(file, "utf8") === text) return;
  } catch {}
  try {
    writeAtomically(file, text);
  } catch {}
}

/**
 * How often Vibe compacted the session whose unified store folder is `transcriptPath`: the compaction_count of the
 * checkpoint of the generation that CURRENT names. 0 when any of it can't be read.
 */
export function compactionCount(transcriptPath) {
  if (!transcriptPath) return 0;
  try {
    const { generation } = JSON.parse(fs.readFileSync(path.join(transcriptPath, "CURRENT"), "utf8"));
    if (typeof generation !== "string" || !generation || generation.includes("/") || generation.includes("..")) return 0;
    const checkpoint = JSON.parse(fs.readFileSync(path.join(transcriptPath, "generations", generation, "checkpoint.json"), "utf8"));
    const count = checkpoint.compaction_count;
    return Number.isInteger(count) && count > 0 ? count : 0;
  } catch {
    return 0;
  }
}

/**
 * The source the SessionStart hooks of this turn run with: "startup" for a session id they haven't run for, "compact"
 * when the session's compaction count rose since they last ran, "" when they don't run. Records the id and the count
 * when they run.
 */
function sessionStartSource(stateFolder, sessionId, compactions) {
  const file = path.join(stateFolder, STATE_FILE);
  let prev = {};
  try {
    prev = JSON.parse(fs.readFileSync(file, "utf8")) || {};
  } catch {}
  let source = "";
  if (prev.sessionId !== sessionId) source = "startup";
  else if (compactions > (prev.compactions ?? 0)) source = "compact";
  if (!source) return "";
  try {
    writeAtomically(file, JSON.stringify({ sessionId, compactions }));
  } catch {}
  return source;
}

// Only the fixed config/messages.toml text may reach a result. The work folder is writable by tools.
const RECALL_REMINDER = "Looking for a past decision? Check memory and try `continuum recall`.";
const hash = (value) => createHash("sha256").update(JSON.stringify(value)).digest("hex");
const hasId = (id) => typeof id === "string" && id.trim() !== "";
const prefix = (sessionId) => `vibe-reminder-${hash(sessionId)}-`;
const marker = (work, sessionId, toolCallId) => path.join(work, prefix(sessionId) + hash([sessionId, toolCallId]));

function stageReminder(work, sessionId, toolCallId, text) {
  if (!work || !hasId(sessionId) || !hasId(toolCallId) || text !== RECALL_REMINDER) return;
  try {
    writeAtomically(marker(work, sessionId, toolCallId), "");
  } catch {} // Missing storage must not deny the lookup.
}

function takeReminder(work, sessionId, toolCallId) {
  if (!work || !hasId(sessionId) || !hasId(toolCallId)) return "";
  try {
    // Only one post_tool process can unlink the marker. Never read its contents.
    fs.unlinkSync(marker(work, sessionId, toolCallId));
    return RECALL_REMINDER;
  } catch {
    return "";
  }
}

function clearReminders(work, sessionId) {
  if (!work || !hasId(sessionId)) return;
  const start = prefix(sessionId);
  try {
    for (const file of fs.readdirSync(work)) {
      if (file.startsWith(start) && /^[a-f0-9]{64}(?:\.\d+)?$/.test(file.slice(start.length))) {
        try { fs.unlinkSync(path.join(work, file)); } catch {}
      }
    }
  } catch {}
}

/** The answer Vibe reads for one point, from its input. Throws when a check fails; main decides what that means. */
export async function handlePoint(point, input = {}, { folder = process.cwd(), work = "", home = os.homedir() } = {}) {
  const opts = { cwd: folder };
  switch (point) {
    case "pre_tool": {
      const refused = pathRefusal(input.tool_name, input.tool_input || {}, { folder, home });
      if (refused) return { decision: "deny", reason: refused };
      const forClaude = claudeHookInput("PreToolUse", input, folder);
      const answer = await dispatch(loadHooks(folder), "PreToolUse", forClaude.tool_name, forClaude, opts);
      if (answer.block) return { decision: "deny", reason: answer.reason };
      stageReminder(work, input.session_id, input.tool_call_id, answer.recallReminder);
      return {};
    }
    case "post_tool": {
      const forClaude = claudeHookInput("PostToolUse", input, folder);
      await dispatch(loadHooks(folder), "PostToolUse", forClaude.tool_name, forClaude, opts);
      const reminder = takeReminder(work, input.session_id, input.tool_call_id);
      return reminder ? { hook_specific_output: { additional_context: reminder } } : {};
    }
    case "pre_agent": {
      clearReminders(work, input.session_id);
      if (input.parent_session_id) return {};
      const hooks = loadHooks(folder);
      const contexts = [];
      const source = sessionStartSource(work || folder, input.session_id, compactionCount(input.transcript_path));
      if (source) {
        const started = await dispatch(hooks, "SessionStart", source, claudeHookInput("SessionStart", input, folder, source), opts);
        contexts.push(started.context);
      }
      const submitted = await dispatch(hooks, "UserPromptSubmit", "", claudeHookInput("UserPromptSubmit", input, folder), opts);
      if (submitted.block) return { decision: "deny", reason: submitted.reason };
      contexts.push(submitted.context);
      const combined = contexts.filter(Boolean).join("\n");
      return combined ? { hook_specific_output: { additional_context: combined } } : {};
    }
    case "post_agent": {
      clearReminders(work, input.session_id);
      if (input.parent_session_id) return {};
      const answer = await dispatch(loadHooks(folder), "Stop", "", claudeHookInput("Stop", input, folder), opts);
      if (answer.block) {
        process.stderr.write(`vibe: a Stop hook asked to keep the turn going (${answer.reason}); Vibe's post_agent can't, so the turn ends (RFC #127).\n`);
      }
      return {};
    }
    default:
      return {};
  }
}

/** The wrapper: reads one point's input, records the session, runs the point and prints its answer. */
export async function main(argv = process.argv, stdin = process.stdin) {
  // Paseo's catalogue fetch, the version check and a run by hand start vibe-acp outside a session (pod/bin/harness): no
  // hook runs there, and the point's input is read to its end so Vibe's write doesn't hit a closed pipe.
  if (process.env.CONTINUUM_VIBE_CATALOGUE === "1") {
    for await (const chunk of stdin) void chunk;
    process.stdout.write("{}");
    return;
  }
  const point = argv[2] || "";
  const folder = argv[3] || process.cwd();
  const work = argv[4] || "";
  const home = process.env.HOME || os.homedir();
  try {
    let text = "";
    for await (const chunk of stdin) text += chunk;
    const input = text.trim() ? JSON.parse(text) : {};
    recordConversation(work, input);
    process.stdout.write(JSON.stringify(await handlePoint(point, input, { folder, work, home })));
  } catch (error) {
    // A broken wrapper must not be a way around the path check: pre_tool refuses, the other points proceed.
    if (point === "pre_tool") {
      process.stdout.write(JSON.stringify({ decision: "deny", reason: `vibe's path check failed (${error}), so the call didn't run.` }));
    } else {
      process.stdout.write("{}");
    }
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main();
