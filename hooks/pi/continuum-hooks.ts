// @ts-nocheck
// continuum-hooks.ts: the pi extension that pod/bin/harness loads for every pi session (RFC #125). It runs the hooks
// of a session, written in Claude Code's form, for pi 1.7.0's extension events, as the omp extension that pi replaced
// did for omp's (spec/extending.md, A role of the resident's own; CV2-224). The hooks come from pi-hooks.json in the
// session's folder. A session without that file has no hooks, and the extension does nothing.
//
//   tool_call              -> PreToolUse        deny / exit 2 -> {block, reason}; context -> a next-turn message,
//                                               lookup reminders wait for the matching tool_result
//   tool_result            -> PostToolUse       a block or context -> a text part appended to the result; with
//                                               tool_use_id and is_error, which the Sessions tab's board reads
//   input                  -> UserPromptSubmit  block -> {action: "handled"}; context is held for before_agent_start
//   before_agent_start                          returns the held prompt context as a hidden message; for a user
//                                               prompt that came without an input event, it runs UserPromptSubmit
//                                               itself, context only
//   agent_start            -> UserPromptSubmit with an empty prompt, for a run neither input nor before_agent_start
//                             ran it for (a run a custom message started); context -> next turn
//   session_start          -> SessionStart (startup, or resume when pi resumed a session file)
//   session_before_compact -> PreCompact, which reports and never cancels the compaction
//   session_compact        -> SessionStart (compact)
//   turn_end               -> Stop, for every turn that ends with stopReason "stop" (a reply); block -> the reason
//                             as a next-turn message that starts a turn
//   agent_end              -> Stop, when turn_end didn't take the run's last message
//
// pi 1.7.0 has no session_stop event, so the omp extension's handler for it has no counterpart here.
//
// Cost: no process of its own; per event it starts the matching hook commands, the same commands Claude Code starts
// for the same event.
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

export const SOFT_MS = 25_000;
export const CUSTOM = "continuum-hooks";
export const HOOKS_FILE = "pi-hooks.json";

// pi tool name -> the name Claude Code's hooks match on
export const TOOL_NAMES = { bash: "Bash", powershell: "Bash", read: "Read", write: "Write", edit: "Edit", grep: "Grep",
  find: "Glob", ls: "LS" };

export const claudeTool = (name) => TOOL_NAMES[name] || name;

/** pi's tool input in the shape Claude Code's hooks read (file_path where pi says path, run_in_background). */
export function claudeInput(name, input = {}) {
  const i = { ...input };
  if (i.path !== undefined && i.file_path === undefined && ["read", "write", "edit"].includes(name)) { i.file_path = i.path; delete i.path; }
  if (name === "bash" || name === "powershell") { i.run_in_background = !!(i.async ?? i.run_in_background); delete i.async; }
  return i;
}

/** The hook groups for each event from the session's pi-hooks.json, or none. */
export function loadHooks(dir) {
  try { return JSON.parse(fs.readFileSync(path.join(dir, HOOKS_FILE), "utf8")).hooks || {}; } catch { return {}; }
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

/** Claude Code's hook answer plus pi's separate reminder for a tool result. */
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
  if (event === "PreToolUse" && typeof h.recallReminder === "string" && h.recallReminder.trim()) out.recallReminder = h.recallReminder;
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

const textOf = (content) => typeof content === "string" ? content
  : Array.isArray(content) ? content.map((c) => (typeof c === "string" ? c : c?.text || "")).join("") : "";

/** The text of the last assistant message pi hands agent_end. */
export function lastAssistant(messages = []) {
  for (let i = messages.length - 1; i >= 0; i--) if (messages[i]?.role === "assistant") return textOf(messages[i].content);
  return "";
}

/** The extension. `deps` is for tests: {dir, dispatch, softMs} in place of the folder, `dispatch` and SOFT_MS. */
export default function continuumHooks(pi, deps = {}) {
  const dir = deps.dir || process.env.HOME || process.cwd();
  const hooks = loadHooks(dir);
  if (!Object.keys(hooks).length) return;
  // pod/bin/harness exported the role's variables (role.env) into pi's environment, which the hooks inherit.
  const opts = { cwd: dir, env: { ...process.env } };
  // continued: the next run is a stop check's continuation, which runs no prompt hooks (as in Claude Code)
  let promptContext = "", promptRan = false, stopActive = false, continued = false;
  // the replies turn_end already ran the stop checks for, within this run
  let handled = new WeakSet(), handledText = "", lastTook = false;
  const wasHandled = (m) => !!m && (handled.has?.(m) || (handledText !== "" && textOf(m?.content ?? m) === handledText)
    || (lastTook && textOf(m?.content ?? m) === ""));
  const base = (ctx, event) => ({
    hook_event_name: event, cwd: dir,
    session_id: ctx?.sessionManager?.getSessionId?.() || process.env.CONTINUUM_SESSION || "pi",
    transcript_path: ctx?.sessionManager?.getSessionFile?.() || "",
    harness: "pi",
  });
  const run = (event, matchValue, input) => (deps.dispatch || dispatch)(hooks, event, matchValue, input, opts);
  const say = (content, triggerTurn = false) => pi.sendMessage({ customType: CUSTOM, content, display: true }, { deliverAs: "nextTurn", triggerTurn });
  const ctxNote = (event, text) => say(`${event} hook additional context: ${text}`);
  const stopNote = (reason) => say(`Stop hook feedback: ${reason}`, true);
  // A handler that isn't a tool's answers within SOFT_MS and delivers a later answer as a next-turn message, as the
  // omp extension did, so a slow hook doesn't hold pi's run.
  const soft = (p, late) => Promise.race([p, new Promise((r) => setTimeout(() => r(null), deps.softMs ?? SOFT_MS))])
    .then((v) => { if (v === null) p.then(late); return v; });

  // Keep pairs local to the run, even if a hook finishes after agent_end.
  let reminders = new Map();
  pi.on("tool_call", async (e, ctx) => {
    const pairs = reminders;
    pairs.delete(e.toolCallId);
    const name = claudeTool(e.toolName);
    const r = await run("PreToolUse", name, { ...base(ctx, "PreToolUse"), tool_name: name, tool_input: claudeInput(e.toolName, e.input), tool_use_id: e.toolCallId });
    if (r.block) return { block: true, reason: r.reason };
    if (r.recallReminder && e.toolCallId) pairs.set(e.toolCallId, r.recallReminder);
    if (r.context) ctxNote("PreToolUse", r.context);
  });

  pi.on("tool_result", async (e, ctx) => {
    const reminder = reminders.get(e.toolCallId);
    reminders.delete(e.toolCallId);
    const name = claudeTool(e.toolName);
    // tool_use_id pairs the result with its call, as Claude Code's PostToolUse input does; is_error is pi's word for a
    // failed call, which Claude Code sends as PostToolUseFailure. The board's hook reads both (CV2-281).
    const r = await soft(run("PostToolUse", name, { ...base(ctx, "PostToolUse"), tool_name: name, tool_input: claudeInput(e.toolName, e.input),
      tool_response: textOf(e.content), tool_use_id: e.toolCallId, is_error: e.isError === true }),
      (late) => { const t = [late.reason, late.context].filter(Boolean).join("\n"); if (t) ctxNote("PostToolUse", t); });
    const t = r && [r.reason, r.context].filter(Boolean).join("\n");
    if (!t && !reminder) return;
    const content = Array.isArray(e.content) ? [...e.content] : [{ type: "text", text: textOf(e.content) }];
    if (t) content.push({ type: "text", text: `\nPostToolUse hook additional context: ${t}` });
    if (reminder) content.push({ type: "text", text: `\n${reminder}` });
    // Replacing content alone clears pi's structured result for programmatic callers.
    return e.structuredContent === undefined ? { content } : { content, structuredContent: e.structuredContent };
  });

  pi.on("agent_start", async (_e, ctx) => {
    handled = new WeakSet(); handledText = ""; lastTook = false;
    if (promptRan) { promptRan = false; return; }
    if (continued) { continued = false; return; }
    const r = await soft(run("UserPromptSubmit", "", { ...base(ctx, "UserPromptSubmit"), prompt: "" }), (late) => { if (late.context) ctxNote("UserPromptSubmit", late.context); });
    if (r?.context) ctxNote("UserPromptSubmit", r.context);
  });

  pi.on("input", async (e, ctx) => {
    promptContext = ""; promptRan = true;
    const r = await soft(run("UserPromptSubmit", "", { ...base(ctx, "UserPromptSubmit"), prompt: e.text || "" }),
      (late) => { if (late.context) ctxNote("UserPromptSubmit", late.context); });
    if (!r) return;
    if (r.block) { promptRan = false; say("UserPromptSubmit hook stopped that prompt: " + r.reason); return { action: "handled" }; }
    promptContext = r.context;
  });

  pi.on("before_agent_start", async (e, ctx) => {
    let c = promptContext; promptContext = "";
    if (continued) { continued = false; promptRan = true; return; }
    if (!promptRan && e?.messageType === "user" && typeof e.prompt === "string") {
      const r = await soft(run("UserPromptSubmit", "", { ...base(ctx, "UserPromptSubmit"), prompt: e.prompt }), (late) => { if (late.context) ctxNote("UserPromptSubmit", late.context); });
      c = r?.context || "";
      promptRan = true;
    }
    if (c) return { message: { customType: CUSTOM, content: "UserPromptSubmit hook additional context: " + c, display: false } };
  });

  const start = (source, ctx) => soft(run("SessionStart", source, { ...base(ctx, "SessionStart"), source }), (late) => { if (late.context) ctxNote("SessionStart", late.context); })
    .then((r) => { if (r?.context) ctxNote("SessionStart", r.context); });
  pi.on("session_start", async (e, ctx) => start(e?.reason === "resume" ? "resume" : "startup", ctx));
  pi.on("session_compact", async (_e, ctx) => start("compact", ctx));

  // The board's hook sees a compaction start, as Claude Code's PreCompact shows it. The handler returns nothing, so
  // no hook can cancel pi's compaction.
  pi.on("session_before_compact", async (e, ctx) => {
    await soft(run("PreCompact", "", { ...base(ctx, "PreCompact"), trigger: e?.reason === "manual" ? "manual" : "auto",
      custom_instructions: e?.customInstructions || "" }), () => {});
  });

  pi.on("turn_end", async (e, ctx) => {
    const m = e?.message;
    if (m?.role !== "assistant" || m.stopReason !== "stop") { lastTook = false; return; }
    if (ctx?.isSubagent) return;
    handled.add(m); handledText = textOf(m.content); lastTook = true;
    const input = { ...base(ctx, "Stop"), stop_hook_active: stopActive, last_assistant_message: handledText };
    const act = (r) => { if (r?.block) { stopActive = true; continued = true; stopNote(r.reason); } else { stopActive = false; continued = false; } };
    const r = await soft(run("Stop", "", input), act);
    if (r) act(r);
  });

  pi.on("agent_end", async (e, ctx) => {
    reminders = new Map();
    const lastMsg = [...(e?.messages || [])].reverse().find((m) => m?.role === "assistant");
    if (wasHandled(lastMsg)) return;
    if (ctx?.isSubagent) return;
    const input = { ...base(ctx, "Stop"), stop_hook_active: stopActive, last_assistant_message: lastAssistant(e?.messages) };
    const act = (r) => { if (r?.block) { stopActive = true; continued = true; stopNote(r.reason); } else stopActive = false; };
    const r = await soft(run("Stop", "", input), act);
    if (r) act(r);
  });
}
