// continuum-hooks.mjs: the hook command that .agents/hooks.json registers for every agy session (RFC #75). agy runs
// a hook's command with its event's JSON on stdin; this wrapper translates that input to Claude Code's hook input,
// runs the hooks continuumd wrote into agy-hooks.json, and translates the answers back:
//
//   SessionStart -> SessionStart   context -> injectSteps[].systemMessage
//   PreInvocation                  preceding lookups -> injectSteps[].systemMessage
//   PreToolUse   -> PreToolUse     deny -> {decision: "deny", reason}
//   PostToolUse  -> PostToolUse    the board only reports; {} goes back
//   Stop         -> Stop           block -> {decision: "continue", reason}
//
// Before PreToolUse runs a hook, the path check refuses a call that names the sandbox's read list, a write under agy's
// own folder ~/.gemini, and a command that names a path under ~/.gemini, as pod/pi/continuum-paths.ts refuses pi's
// tools ~/.pi: agy's process may open its sign-in, and its tools may not. ~/.gemini/antigravity-cli is on the read
// list with brain/ in its allowRead, so agy's tools read the conversations under brain/ and not the sign-in (task
// 7e074ce). A bash command may read brain/ too when every path it names is under brain/, it stays in the session's
// folder, it only reads and it does not name a form the check can't resolve (task e836ac8, bashRefusal). A bash command
// with a ~user, ~+ or ~- path is refused (task e836ac8). The read list is hidden by the sandbox already, and the sentence
// says why.
//
// agy has no UserPromptSubmit, PostToolUseFailure, PreCompact or subagent events. A role's hooks on those don't run,
// and the Sessions tab's board sees SessionStart, each tool call and each Stop; the rest is in RFC #75's CV2 row.
//
// Its arguments are the event, the start folder (agy-hooks.json) and the work folder, where it records the conversation
// that agy names on each event's input, so continuumd finds the session's transcript (`recordConversation`).
//
// Cost: one node process per agy hook event. It starts only the matching hook commands, as Claude Code does.
import { spawn } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { expand, lists, refusal, under, wordsOf } from "../paths.mjs";

export const HOOKS_FILE = "agy-hooks.json";

// agy's tool name -> the name Claude Code's hooks match on. agy 1.5.19 calls its file tools read_file, write_file and
// edit_file, as session 2530's transcript showed on Dec 2 (task 74f945e); the older names stay.
export const TOOL_NAMES = {
  run_command: "Bash",
  read_file: "Read",
  write_file: "Write",
  edit_file: "Edit",
  view_file: "Read",
  write_to_file: "Write",
  replace_file_content: "Edit",
  multi_replace_file_content: "Edit",
  list_dir: "LS",
  grep_search: "Grep",
  find_by_name: "Glob",
  read_url_content: "WebFetch",
  search_web: "WebSearch",
  invoke_subagent: "Agent",
  manage_subagents: "Agent",
  schedule: "Schedule",
  ask_question: "AskUserQuestion",
  generate_image: "GenerateImage",
};

/** The Claude Code tool name of an agy tool call. */
export const claudeTool = (name) => TOOL_NAMES[name] || name;

/** agy's tool arguments in the shape Claude Code's hooks read. */
export function claudeInput(name, args = {}) {
  const i = { ...args };
  switch (name) {
    case "run_command":
      return { command: args.CommandLine ?? args.command ?? "", ...(args.Cwd ? { cwd: args.Cwd } : {}) };
    case "read_file": {
      // Read's offset is the first line and its limit the number of lines; read_file names the first and last line.
      const start = lineNumber(args.StartLine), end = lineNumber(args.EndLine);
      return {
        file_path: args.Path ?? args.path ?? "",
        ...(start !== undefined ? { offset: start } : {}),
        ...(end !== undefined ? { limit: Math.max(end - (start ?? 1), 0) + 1 } : {}),
      };
    }
    case "write_file":
      return { file_path: args.Path ?? args.path ?? "", content: args.Content ?? "" };
    case "edit_file":
      return { file_path: args.Path ?? args.path ?? "", old_string: args.Target ?? "", new_string: args.Replacement ?? "" };
    case "view_file":
      return { file_path: args.AbsolutePath ?? args.Path ?? args.path ?? "" };
    case "write_to_file":
      return {
        file_path: args.TargetFile ?? args.path ?? "",
        content: args.CodeContent ?? "",
        ...(args.Overwrite !== undefined ? { overwrite: args.Overwrite } : {}),
      };
    case "replace_file_content":
    case "multi_replace_file_content":
      return {
        file_path: args.TargetFile ?? args.path ?? "",
        old_string: args.TargetContent ?? "",
        new_string: args.ReplacementContent ?? "",
      };
    case "list_dir":
      return { file_path: args.DirectoryPath ?? args.path ?? "" };
    case "grep_search":
      return {
        pattern: args.Query ?? "",
        path: args.SearchPath ?? "",
        ...(args.CaseInsensitive !== undefined ? { "-i": args.CaseInsensitive } : {}),
      };
    case "find_by_name":
      return { pattern: args.Pattern ?? "", path: args.SearchDirectory ?? "" };
    case "read_url_content":
      return { url: args.Url ?? "" };
    case "search_web":
      return { query: args.query ?? "" };
    case "invoke_subagent":
      return { prompt: args.Prompt ?? args.prompt ?? "", ...(args.Role ? { role: args.Role } : {}) };
    default:
      return i;
  }
}

/** A line number from agy's arguments, a number or a numeric string, or undefined. */
function lineNumber(value) {
  const n = typeof value === "string" && value.trim() ? Number(value) : value;
  return Number.isInteger(n) && n > 0 ? n : undefined;
}

/** The tool call's path check, as an agy tool name and its arguments, or "" when the call may go on. */
export function pathRefusal(name, args = {}, { folder = process.cwd(), home = os.homedir() } = {}) {
  const options = { folder, home, own: path.join(home, ".gemini"), harness: "agy", called: name };
  switch (name) {
    case "run_command":
      return bashRefusal(args.CommandLine ?? args.command ?? "", args.Cwd, options);
    case "read_file":
      return refusal("read", { path: args.Path ?? args.path ?? "" }, options);
    case "write_file":
      return refusal("write", { path: args.Path ?? args.path ?? "" }, options);
    case "edit_file":
      return refusal("edit", { path: args.Path ?? args.path ?? "" }, options);
    case "view_file":
    case "list_dir":
    case "grep_search":
    case "find_by_name":
      return refusal("read", { path: args.AbsolutePath ?? args.DirectoryPath ?? args.SearchPath ?? args.SearchDirectory ?? args.path ?? "" }, options);
    case "write_to_file":
      return refusal("write", { path: args.TargetFile ?? args.path ?? "" }, options);
    case "replace_file_content":
    case "multi_replace_file_content":
      return refusal("edit", { path: args.TargetFile ?? args.path ?? "" }, options);
    default:
      return "";
  }
}

// agy's shell reads its conversations under brain/ (task e836ac8), as its read tools do. The check resolves a command's
// paths against the session's folder, so a command that moves to another directory can't name brain/: cd, pushd and
// popd, or a Cwd other than the folder, would move its relative paths where the check doesn't look.
const CHANGES_DIRECTORY = /(?:^|[;&|(`\n])\s*(?:cd|pushd|popd)(?=[\s;&|)`]|$)/;

// The commands that may run where a command names brain/: they only read. sed is out, since its w command writes a file
// and its e command runs one, and file is out, since file -C writes a magic file.
const READERS = new Set(["cat", "head", "tail", "wc", "grep", "ls", "jq"]);

// A quoted span or an escaped character, as the shell reads it: a single-quoted span does not process escapes, a
// double-quoted span lets a backslash escape the character after it, and a backslash outside quotes escapes the
// character after it.
const QUOTE_OR_ESCAPE = /'[^']*'|"(?:\\[\s\S]|[^"\\])*"|\\[\s\S]/g;

/** The command as the shell passes it on to the program: its quotes removed, and the text inside them kept. The path
 * check reads the command this way, so brain/".." is checked as brain/... */
function passedOn(command) {
  return command.replace(QUOTE_OR_ESCAPE, (token) => {
    if (token[0] === "'") return token.slice(1, -1);
    if (token[0] === '"') return token.slice(1, -1).replace(/\\([$`"\\\n])/g, "$1");
    return token.slice(1);
  });
}

/** The command's syntax as the shell reads it, for the checks of what the shell expands: quotes are taken off, and each
 * quoted character becomes `_`, except a dot or a slash, which the shell reads as part of a path, and, inside double
 * quotes, a $ or a backtick, which the shell still expands. ${HOME} reads as $HOME, and $HOME stays whole inside double
 * quotes. An unquoted backslash stays, so the check can refuse it. */
function syntaxOf(command) {
  return command.replace(/\$\{HOME\}/g, () => "$HOME").replace(QUOTE_OR_ESCAPE, (token) => {
    if (token[0] === "\\") return token;
    if (token[0] === "'") return token.slice(1, -1).replace(/[^.\/]/g, "_");
    return token.slice(1, -1).replace(/\$HOME(?!\w)|[\s\S]/g, (m) => (m.length > 1 || /[$`.\/]/.test(m) ? m : "_"));
  });
}

// A tilde that names another user (~continuum), or $PWD or $OLDPWD (~+ and ~-), which the check can't resolve. A tilde
// followed by a slash, a space or the end of the command is the home folder and passes. A quoted tilde is not expanded.
const OTHER_USER_TILDE = /(?:^|[\s;&|()=:<>])~(?![\/\s;&|()]|$)/;

/** The first form in a command's syntax that the check can't resolve, as a phrase for the refusal, or "" when the command does not contain one. */
function unfollowed(syntax) {
  if (syntax.includes("\\")) return "a backslash";
  if (/['"]/.test(syntax)) return "an unclosed quote";
  if (/`|\$\(|[<>]\(/.test(syntax)) return "a command substitution";
  if (/\$(?!HOME(?!\w))/.test(syntax)) return "a $ other than $HOME";
  if (/[{}]/.test(syntax)) return "a brace";
  if (syntax.includes("[")) return "a bracket";
  if (/(?:^|[\s\/;&|()=<>])\.[^\s\/;&|()=<>]*[*?]/.test(syntax)) return "a glob in a name that starts with a dot";
  return "";
}

/** Whether a command's syntax only reads: no redirect writes out of the shell (2>/dev/null and 2>&1 aside), and each of
 * its commands starts with one of READERS. */
function readsOnly(syntax) {
  if (syntax.replace(/\d*>&\d+(?![\w./-])|\d*>>?\s*\/dev\/null(?![\w./-])/g, "").includes(">")) return false;
  return syntax.split(/[;|()\n]|(?<![<>])&/).every((segment) => {
    const first = segment.trim().split(/\s+/)[0];
    return first === "" || READERS.has(first);
  });
}

// The rule that the refusals under brain/ state: what a shell may do there.
const READ_ONLY = "From a shell, brain/ is read-only. cat, head, tail, wc, grep, ls and jq may read it. A command may not "
  + "redirect out of the shell (2>/dev/null and 2>&1 aside), substitute a command, or use a $ other than $HOME, a brace, a "
  + "bracket, a backslash or a glob in a name that starts with a dot (spec/files.md, What a session can't read).";

/** The sentence that refuses a bash command, or "" when it may go on. A command that names a ~user path is refused
 * whatever else it names. A command that does not name a path under brain/ gets refusal's check. One that names brain/
 * passes only when every path it names is under brain/ (or under /dev, as the one of 2>/dev/null is, since /dev/null keeps
 * no data), it moves nowhere, it does not contain a form the check can't resolve, and it only reads. A path that climbs
 * out of brain/ with dot-dot is refused whatever else the command names. */
function bashRefusal(command, cwd, options) {
  const { folder, home, own, harness } = options;
  const brain = path.join(own, "antigravity-cli", "brain");
  const here = path.resolve(folder);
  const at = (p) => path.resolve(folder, expand(p, home));
  const opts = { ...options, list: options.list ?? lists(folder, home, own) };
  const text = String(command);
  const syntax = syntaxOf(text);
  if (OTHER_USER_TILDE.test(syntax)) {
    return `This command names a path that starts with ~ and a name, or with ~+ or ~-. ${harness} can't resolve that path, so it didn't run the command. Write the path from ~/ or $HOME instead (spec/files.md, What a session can't read).`;
  }
  const plain = passedOn(text);
  const words = wordsOf(plain);
  for (const word of words) {
    const raw = expand(word, home);
    if ((raw === brain || raw.startsWith(brain + "/")) && !under(raw, brain)) {
      return `${word} climbs out of brain/ with .., so ${harness} didn't run the command. A command reads brain/ only at paths under it (spec/files.md, What a session can't read).`;
    }
  }
  if (!words.some((word) => under(at(word), brain))) return refusal("bash", { command: plain }, opts);
  const moves = CHANGES_DIRECTORY.test(text) || (typeof cwd === "string" && cwd.trim() !== "" && at(cwd.trim()) !== here);
  const others = words.filter((word) => !under(at(word), brain) && !under(at(word), "/dev"));
  for (const word of others) {
    const why = refusal("bash", { command: word }, opts);
    if (why) return why;
  }
  if (moves || others.length > 0) {
    return `This command names brain/ with another path, or moves to another directory, so ${harness} didn't run it. A command `
      + "reads brain/ only when every path it names is under brain/ and it stays in the session's folder: run the read on its own "
      + "(spec/files.md, What a session can't read).";
  }
  const form = unfollowed(syntax);
  if (form) return `This command names brain/ with ${form}. ${harness} can't resolve that form, so it didn't run the command. ${READ_ONLY}`;
  if (!readsOnly(syntax)) return `This command names brain/ with something other than a read, so ${harness} didn't run it. ${READ_ONLY}`;
  return "";
}

/** The hook groups for each event from the session's agy-hooks.json, or none. */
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

/** Keep lookup reminders separate from ordinary context, which agy drops on PreToolUse. */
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

/** The Claude Code hook input of one agy event. */
export function claudeHookInput(event, input = {}, folder = process.cwd()) {
  const tool = input.toolCall || {};
  const common = {
    session_id: input.conversationId,
    transcript_path: input.transcriptPath,
    cwd: input.cwd || input.workspacePaths?.[0] || folder,
    hook_event_name: event,
  };
  switch (event) {
    case "SessionStart":
      return { ...common, source: "startup", model: input.modelName };
    case "PreToolUse": {
      // agy loads Serena lazily. Give the situation hook the same name and command as a direct call (CV2-606).
      const args = tool.args || {};
      const shell = tool.name === "call_mcp_tool" && args.ServerName === "serena" && args.ToolName === "execute_shell_command";
      return {
        ...common,
        structured: true,
        tool_name: shell ? "mcp__serena__execute_shell_command" : claudeTool(tool.name),
        tool_input: shell ? args.Arguments : claudeInput(tool.name, args),
        ...(tool.id || input.toolCallId ? { tool_use_id: tool.id || input.toolCallId } : {}),
      };
    }
    case "PostToolUse":
      return {
        ...common,
        tool_name: claudeTool(tool.name),
        tool_input: claudeInput(tool.name, tool.args || {}),
        ...(tool.id ? { tool_use_id: tool.id } : {}),
        tool_response: input.result ?? input.error ?? {},
        is_error: typeof input.error === "string" && input.error.trim().length > 0,
      };
    default:
      return common;
  }
}

/**
 * The answer agy reads for one event: its JSON shape, or {}. agy 1.5.19 requires `decision` on a PreToolUse answer
 * and denies a call whose answer lacks it, so a call no hook refuses gets {decision: "allow"}.
 */
export function agyAnswer(event, answer) {
  if (event === "PreToolUse") return answer.block ? { decision: "deny", reason: answer.reason } : { decision: "allow" };
  if (event === "Stop" && answer.block) return { decision: "continue", reason: answer.reason };
  if (event === "SessionStart" && answer.context) {
    return { injectSteps: [{ systemMessage: { systemMessage: answer.context } }] };
  }
  return {};
}

// The work folder's record of agy's conversation, harness/agy.rs's CONVERSATION.
export const CONVERSATION = "agy-conversation.json";

/**
 * Records the conversation that the event's input names in the work folder's agy-conversation.json, which continuumd
 * reads to find the session's transcript (harness/agy.rs, `file`). Every event names it, and a session can start a
 * new conversation, so each event writes it when it changed. A failed write leaves the event as it was.
 */
export function recordConversation(work, input = {}) {
  if (!work || (!input.transcriptPath && !input.conversationId)) return;
  const text = JSON.stringify({ conversationId: input.conversationId || "", transcriptPath: input.transcriptPath || "" });
  const file = path.join(work, CONVERSATION);
  try {
    if (fs.readFileSync(file, "utf8") === text) return;
  } catch {}
  try {
    const temporary = `${file}.${process.pid}`;
    fs.writeFileSync(temporary, text);
    fs.renameSync(temporary, file);
  } catch {}
}

// The work folder is writable by tools. Store only an empty marker for this
// exact message (config/messages.toml), never text to replay as a system message.
const RECALL_REMINDER = "Looking for a past decision? Check memory and try `continuum recall`.";
const key = (id) => typeof id === "string" && id.trim() ? createHash("sha256").update(id).digest("hex") : "";

function reminderFolder(work, input) {
  const conversation = key(input?.conversationId);
  return work && conversation ? path.join(work, "agy-reminders-" + conversation) : "";
}

// Only PreInvocation opens a batch. Capture its unique path before dispatch:
// a late writer must not recreate it or follow the next turn's invocation zero.
function currentBatch(folder) {
  for (const entry of fs.readdirSync(folder, { withFileTypes: true })) {
    const match = /^(\d+)-([a-f0-9]{32})$/.exec(entry.name);
    if (entry.isDirectory() && match) {
      return { path: path.join(folder, entry.name), num: Number(match[1]), generation: match[2] };
    }
  }
}

function stageReminder(work, batch, toolCallId, text) {
  if (!work || !batch || text !== RECALL_REMINDER) return;
  const call = key(toolCallId);
  if (!call) return;
  try {
    // Exclusive creation publishes a complete marker in one operation. A
    // duplicate hook for this ID can't replace it or add a second reminder.
    fs.writeFileSync(path.join(batch.path, batch.generation + "." + call), "", { flag: "wx" });
  } catch {}
}

function beforeInvocation(work, input) {
  const folder = reminderFolder(work, input);
  const n = input.invocationNum;
  if (!folder || !Number.isSafeInteger(n) || n < 0) return {};
  if (n === 0) fs.rmSync(folder, { recursive: true, force: true });
  if (!fs.existsSync(folder)) fs.mkdirSync(folder);
  if (!fs.lstatSync(folder).isDirectory()) return {};
  const previous = currentBatch(folder);
  if (previous && previous.num >= n) return {};
  const generation = randomBytes(16).toString("hex");
  const next = path.join(folder, n + "-" + generation);
  if (!previous) {
    fs.mkdirSync(next);
    return {};
  }

  // Renaming claims the old batch once and opens the next atomically. The
  // generation on each marker separates old calls from any new arrivals.
  fs.renameSync(previous.path, next);
  const injectSteps = [];
  for (const name of fs.readdirSync(next)) {
    const marker = /^([a-f0-9]{32})\.[a-f0-9]{64}$/.exec(name);
    if (marker?.[1] !== previous.generation) continue;
    const file = path.join(next, name);
    try {
      const entry = fs.lstatSync(file);
      fs.unlinkSync(file);
      if (previous.num === n - 1 && entry.isFile() && entry.size === 0) {
        injectSteps.push({ systemMessage: { systemMessage: RECALL_REMINDER } });
      }
    } catch {} // Skip a damaged marker without losing its neighbours.
  }
  return injectSteps.length ? { injectSteps } : {};
}

/** The wrapper: reads one event's input, checks the path, runs the hooks and prints the event's answer. */
export async function main(argv = process.argv, stdin = process.stdin) {
  // Paseo's catalogue fetch in a free seat (task b9a46af) runs agy with a leftover agy-hooks.json: no hook runs there.
  if (process.env.CONTINUUM_AGY_CATALOGUE === "1") {
    for await (const chunk of stdin) void chunk; // read the event to its end, so agy's write doesn't hit a closed pipe
    process.stdout.write(argv[2] === "PreToolUse" ? JSON.stringify({ decision: "allow" }) : "{}");
    return;
  }
  const event = argv[2] || "SessionStart";
  const folder = argv[3] || process.cwd();
  const work = argv[4] || "";
  let input = {};
  try {
    let text = "";
    for await (const chunk of stdin) text += chunk;
    input = text.trim() ? JSON.parse(text) ?? {} : {};
  } catch {
    input = {};
  }
  let batch;
  if (event === "PreToolUse" || event === "Stop") {
    const reminders = reminderFolder(work, input);
    try {
      if (reminders && fs.lstatSync(reminders).isDirectory()) {
        if (event === "Stop") fs.rmSync(reminders, { recursive: true, force: true });
        else batch = currentBatch(reminders);
      }
    } catch {} // An unavailable work folder must not change a hook decision.
  }
  recordConversation(work, input);
  try {
    if (event === "PreInvocation") {
      process.stdout.write(JSON.stringify(beforeInvocation(work, input)));
      return;
    }
    const forClaude = claudeHookInput(event, input, folder);
    if (event === "PreToolUse") {
      const tool = input.toolCall || {};
      const refused = pathRefusal(tool.name, tool.args || {}, { folder, home: process.env.HOME || os.homedir() });
      if (refused) {
        process.stdout.write(JSON.stringify({ decision: "deny", reason: refused }));
        return;
      }
    }
    const hooks = loadHooks(folder);
    const answer = await dispatch(hooks, event, event === "PreToolUse" || event === "PostToolUse" ? forClaude.tool_name : "", forClaude, { cwd: folder });
    if (event === "PreToolUse" && !answer.block) stageReminder(work, batch, forClaude.tool_use_id, answer.recallReminder);
    process.stdout.write(JSON.stringify(agyAnswer(event, answer)));
  } catch (error) {
    // A broken wrapper must not be a way around the path check: PreToolUse refuses, the other events proceed.
    if (event === "PreToolUse") {
      process.stdout.write(JSON.stringify({ decision: "deny", reason: `agy's path check failed (${error}), so the call didn't run.` }));
    } else {
      process.stdout.write("{}");
    }
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main();
