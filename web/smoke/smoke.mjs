// Smoke test of the served UI: a stub Ollama, a real `ellie serve`, and the
// built page run in jsdom. Usage: node smoke.mjs <path to ellie binary> <work dir>
import http from "node:http";
import { spawn } from "node:child_process";
import fs from "node:fs";
import { JSDOM, CookieJar } from "jsdom";

const [bin, work] = process.argv.slice(2);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// Stub Ollama.
const stub = http.createServer((req, res) => {
  let body = "";
  req.on("data", (c) => (body += c));
  req.on("end", async () => {
    const r = JSON.parse(body);
    const names = (r.tools ?? []).map((t) => t.function.name);
    const msgs = r.messages;
    const last = msgs[msgs.length - 1];
    const lastUser = [...msgs].reverse().find((m) => m.role === "user");
    res.setHeader("Content-Type", "application/x-ndjson");
    const chunk = (m, done) =>
      res.write(JSON.stringify({ message: { role: "assistant", content: "", ...m }, done, ...(done ? { done_reason: "stop", prompt_eval_count: 1, eval_count: 1 } : {}) }) + "\n");
    const call = (name, args) => { chunk({ tool_calls: [{ function: { name, arguments: args } }] }, true); res.end(); };
    const text = async (...parts) => {
      for (const p of parts) { chunk({ content: p }, false); await sleep(150); }
      chunk({}, true); res.end();
    };
    if (r.model === "work-model") return text("Hello ", "from work.");
    if (r.model === "work-worker") {
      if (last.role === "tool") return text("Work's ", "lab report.");
      return call("update_task", { steps: [{ text: "Read the results", done: true }] });
    }
    if (names.includes("start_task")) {
      if (last.role === "tool") return text("I've asked for ", "Saturday dentists.");
      if (lastUser?.content.includes("dentist")) return call("start_task", { title: "Dentist", brief: "Find a Saturday dentist.", agent: "worker" });
      if (lastUser?.content === "ask work") return call("start_task", { title: "Lab results", brief: "Read the results.", agent: "work/worker" });
      return text("Hello ", "from the stub.");
    }
    if (last.role === "user" && last.content.includes("after 10")) return text("Lakeview Dental, ", "1:15 PM.");
    if (!msgs.some((m) => m.role === "tool")) return call("update_task", { steps: [{ text: "Search nearby", done: true }] });
    return text("Parkside Dental, ", "9:30 AM.");
  });
});
await new Promise((r) => stub.listen(0, "127.0.0.1", r));
const stubURL = `http://127.0.0.1:${stub.address().port}`;

fs.mkdirSync(work, { recursive: true });
fs.writeFileSync(`${work}/ellie.yaml`, `id: root
listen: 127.0.0.1:7499
data_dir: data
providers:
  local: { kind: ollama, base_url: "${stubURL}" }
agents:
  coordinator: { provider: local, model: test-model, tools: [start_task] }
  worker: { provider: local, model: test-model, tools: [update_task] }
children: [{ id: work, inline: work.yaml }]
`);
fs.writeFileSync(`${work}/work.yaml`, `id: work
data_dir: data-work
providers:
  local: { kind: ollama, base_url: "${stubURL}" }
agents:
  coordinator: { provider: local, model: work-model }
  worker: { provider: local, model: work-worker, tools: [update_task] }
`);
let serve = spawn(bin, ["serve", "-config", `${work}/ellie.yaml`], { stdio: ["ignore", "inherit", "pipe"] });
let stderr = "";
serve.stderr.on("data", (d) => (stderr += d));
let setup;
for (let i = 0; i < 50 && !setup; i++) {
  await sleep(100);
  setup = stderr.match(/\b([A-Z2-7]{26})\b/)?.[1];
}
if (!setup) throw new Error("no setup token in:\n" + stderr);
const base = "http://127.0.0.1:7499";

let failures = 0;
const check = (ok, what) => { console.log(`${ok ? "ok  " : "FAIL"} ${what}`); if (!ok) failures++; };
async function until(fn, what, ms = 5000) {
  for (let t = 0; t < ms; t += 50) { if (fn()) return check(true, what); await sleep(50); }
  check(false, what);
}

try {
  const jar = new CookieJar();
  const html = await (await fetch(base + "/")).text();
  const dom = new JSDOM(html, { url: base + "/", cookieJar: jar, runScripts: "outside-only", pretendToBeVisual: true });
  const w = dom.window;
  w.Element.prototype.scrollIntoView = () => {};
  w.confirm = () => true;
  w.fetch = async (path, opts = {}) => {
    const headers = { ...opts.headers, Origin: base, Cookie: jar.getCookieStringSync(base) };
    const res = await fetch(new URL(path, base), { ...opts, headers });
    for (const c of res.headers.getSetCookie()) jar.setCookieSync(c, base);
    return res;
  };
  const errors = [];
  w.addEventListener("error", (e) => errors.push(e.message));
  w.console.error = (...a) => errors.push(a.join(" "));
  w.eval(await (await fetch(base + "/app.js")).text());
  const doc = w.document;
  const $ = (s) => doc.querySelector(s);
  const type = (el, v) => {
    const proto = el.tagName === "TEXTAREA" ? w.HTMLTextAreaElement.prototype : w.HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value").set.call(el, v);
    el.dispatchEvent(new w.Event("input", { bubbles: true }));
  };

  await until(() => $(".signin"), "sign-in page shows when not signed in");
  type($(".signin input"), "WRONGTOKENWRONGTOKENWRONG2");
  $(".signin").requestSubmit();
  await until(() => $(".signin .error"), "a wrong token shows an error");
  type($(".signin input"), setup);
  $(".signin").requestSubmit();
  await until(() => $(".status.open"), "signing in connects the WebSocket");
  await until(() => $(".messages .empty") && $(".tasks .empty"), "empty chat and task list");

  type($(".composer textarea"), "hello");
  $(".composer").requestSubmit();
  await until(() => [...doc.querySelectorAll(".message.user .text")].some((e) => e.textContent === "hello"), "sent message shows");
  await until(() => $(".message.writing"), "the reply streams in while it is written");
  await until(() => [...doc.querySelectorAll(".message.agent:not(.writing) .text")].some((e) => e.textContent === "Hello from the stub."), "the finished reply shows");
  check($(".composer textarea").value === "", "the composer is cleared after sending");

  type($(".composer textarea"), "find me a dentist");
  $(".composer").requestSubmit();
  await until(() => [...doc.querySelectorAll(".tasks .title")].some((e) => e.textContent === "Dentist"), "the new task appears in the list");
  await until(() => $(".tasks .badge.done"), "the task's state updates live to Done");
  $(".tasks a").click(); // hash navigation
  w.location.hash = $(".tasks a").getAttribute("href");
  await until(() => $(".task h1")?.textContent === "Dentist", "the task page opens");
  await until(() => $(".report .text")?.textContent.includes("Parkside Dental"), "the task page shows the report");
  await until(() => $(".steps li.done"), "the task page shows the finished step");
  check($(".transcript"), "the task page lists what the agent did");
  check(!$(".task header button"), "a finished task offers no cancel button");
  type($(".task .composer textarea"), "Only Saturdays after 10.");
  $(".task .composer").requestSubmit();
  await until(() => [...doc.querySelectorAll(".task .message.user .text")].some((e) => e.textContent === "Only Saturdays after 10."), "a follow-up shows in the task's thread");
  await until(() => $(".report .text")?.textContent.includes("Lakeview Dental"), "the task runs again and its new report shows");

  w.location.hash = "#/routines";
  await until(() => $(".routines .empty"), "the routines page opens, empty");
  [...doc.querySelectorAll(".routines header button")].find((b) => b.textContent === "New routine").click();
  await until(() => $(".routine-form"), "New routine opens the form");
  const field = (label) => [...doc.querySelectorAll(".routine-form label")].find((l) => l.textContent.startsWith(label)).querySelector("input, textarea");
  type(field("Name"), "Inbox sweep");
  type(field("Schedule"), "every morning");
  type(field("Prompt"), "Sort the inbox.");
  $(".routine-form").requestSubmit();
  await until(() => $(".routine-form .error")?.textContent.includes("schedule"), "a bad schedule shows the gateway's error");
  type(field("Schedule"), "0 8 * * 1-5");
  $(".routine-form").requestSubmit();
  await until(() => !$(".routine-form") && $(".routine .title")?.textContent === "Inbox sweep", "the new routine is listed");
  check($(".routine .next")?.textContent.startsWith("Next: "), "the routine shows when it runs next");
  [...doc.querySelectorAll(".routine button")].find((b) => b.textContent === "Run now").click();
  await until(() => [...doc.querySelectorAll(".tasks .title")].some((e) => e.textContent === "Inbox sweep"), "Run now starts a task in the list");
  await until(() => $(".routine a")?.textContent === "Last task", "the routine links its last task");
  $(".routine input[type=checkbox]").click();
  await until(() => $(".routine .next")?.textContent === "Off", "turning a routine off shows it off");
  [...doc.querySelectorAll(".routine button")].find((b) => b.textContent === "Delete").click();
  await until(() => $(".routines .empty"), "deleting the routine empties the page");

  w.location.hash = "#/";
  await until(() => $(".composer"), "back to the main chat");

  const pick = (path) => {
    Object.getOwnPropertyDescriptor(w.HTMLSelectElement.prototype, "value").set.call($(".picker select"), path);
    $(".picker select").dispatchEvent(new w.Event("change", { bubbles: true }));
  };
  await until(() => $(".picker select")?.options.length === 2, "the gateway picker lists root and work");
  pick("work");
  await until(() => $(".messages .empty") && $(".tasks .empty"), "picking work shows its own empty chat and tasks");
  type($(".composer textarea"), "hello work");
  $(".composer").requestSubmit();
  await until(() => [...doc.querySelectorAll(".message.agent:not(.writing) .text")].some((e) => e.textContent === "Hello from work."), "work answers in its own chat");
  pick("");
  await until(() => doc.querySelectorAll(".message").length >= 4 && $(".tasks .badge.done"), "picking root shows root's chat and tasks again");
  check(![...doc.querySelectorAll(".message .text")].some((e) => e.textContent.includes("work")), "work's messages stay out of root's chat");
  serve.kill("SIGINT");
  await until(() => $(".status.offline"), "stopping the gateway shows Offline");
  if (serve.exitCode === null) await new Promise((r) => serve.on("exit", r));
  serve = spawn(bin, ["serve", "-config", `${work}/ellie.yaml`], { stdio: ["ignore", "inherit", "pipe"] });
  serve.stderr.on("data", () => {});
  await until(() => $(".status.open"), "the page reconnects when the gateway is back", 15000);
  await until(() => doc.querySelectorAll(".message").length >= 4 && $(".tasks .badge.done"), "after reconnecting the chat and tasks reload");

  await until(() => $(".picker select")?.options.length === 2, "work is back after the restart");
  type($(".composer textarea"), "ask work");
  $(".composer").requestSubmit();
  await until(() => $(".delegations .title")?.textContent === "Lab results" && $(".delegations .gateway")?.textContent === "work",
    "a task started on work is listed under other gateways");
  await until(() => $(".delegations .badge.done"), "its state updates live to Done", 10000);
  await until(() => [...doc.querySelectorAll(".message.system .text")].some((e) => e.textContent.includes("on gateway work) is done")),
    "work's report comes back to root's main chat");
  $(".delegations a").click();
  await until(() => $(".picker select").value === "work" && $(".task h1")?.textContent === "Lab results",
    "opening it switches to work and shows the task");
  await until(() => $(".report .text")?.textContent.includes("lab report"), "the task page shows work's report");
  check(errors.length === 0, "no errors in the page" + (errors.length ? ": " + errors.join(" | ") : ""));
  w.close();
} finally {
  serve.kill("SIGINT");
  stub.close();
}
console.log(failures ? `${failures} failed` : "all passed");
process.exit(failures ? 1 : 0);
