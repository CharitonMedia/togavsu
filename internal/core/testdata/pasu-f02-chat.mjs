// F02 chat UI contract: searchable authorized card picker, HTML board links,
// office filing without an empty matter folder, and conversation restore.
import assert from "node:assert/strict";
import fs from "node:fs";

const chatSrc = fs.readFileSync(process.argv[2], "utf8");
const pageSrc = fs.readFileSync(process.argv[3], "utf8");

const chatStart = pageSrc.indexOf("data-pasu-chat");
const chatEnd = pageSrc.indexOf('{{define "pasu-form-nav"}}');
const chatSrcPage = pageSrc.slice(chatStart, chatEnd === -1 ? undefined : chatEnd);
assert.equal(chatSrcPage.includes('name="task_id"'), false, "template still has a raw task ID field");
assert.equal(chatSrcPage.includes("Task ID"), false, "template still labels a raw task ID field");
assert.match(pageSrc, /data-chat-task-search/);
assert.match(pageSrc, /data-chat-task-results/);
assert.match(pageSrc, /data-chat-filing-matter-missing/);

assert.equal(chatSrc.includes("/api/v1/pasu/tasks/"), false, "linked cards still navigate to the JSON task API");
assert.match(chatSrc, /task-candidates/);
assert.match(chatSrc, /view=firm/);
assert.match(chatSrc, /[?&]card=/);
assert.match(chatSrc, /return=/);
assert.match(chatSrc, /conversation=/);
assert.match(chatSrc, /missing matter|no matter context|office conversation/i);
assert.match(chatSrc, /Choose a matter folder before filing/);

console.log("pasu-f02-chat: ok");
