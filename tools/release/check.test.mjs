import assert from "node:assert/strict";
import test from "node:test";
import { check } from "./check.mjs";

const tag = "v1.2.3";
const files = {
  "web/package.json": '{"version":"1.2.3"}',
  "web/package-lock.json": '{"version":"1.2.3","packages":{"":{"version":"1.2.3"}}}',
  "README.md": "**v1.2.3**",
  "README.zh-CN.md": "**v1.2.3**",
  "CHANGELOG.md": "## v1.2.3\n\n更新\n",
  "CHANGELOG.en.md": "## v1.2.3\n\nChange\n\n## v1.2.2\nPrevious\n",
};
const run = (change = {}, ref = tag) =>
  check(ref, (path) => change[path] ?? files[path], Object.keys(files));

test("只提取当前标签的英文说明", () => {
  assert.equal(run(), "Change\n");
});

test("标签、锁文件、各语言说明和变更记录必须同步", () => {
  for (const path of Object.keys(files)) {
    assert.throws(() => run({ [path]: files[path].replace("1.2.3", "1.2.30") }), { message: new RegExp(path) });
  }
  assert.throws(() => run({ "CHANGELOG.en.md": "## v1.2.3\n\n## v1.2.2\nOld" }));
  assert.throws(() => run({ "web/package-lock.json": files["web/package-lock.json"].replace('1.2.3"}}', '1.2.4"}}') }));
  for (const bad of ["v1x2x3", "v1.2.3-rc", "v1.2.03", "1.2.3", "v1.2.4"]) {
    assert.throws(() => run({}, bad));
  }
});
