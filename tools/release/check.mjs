import { readFileSync, readdirSync, writeFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const read = (path) => readFileSync(path, "utf8").replaceAll("\r\n", "\n");

// 同时检查本地候选版本和发布标签。只取最上面一节，不能把旧版说明当作新版本发布。
export function check(tag, load = read, files = readdirSync(".")) {
  if (!/^v(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)$/.test(tag)) {
    throw new Error("版本标签应为 vX.Y.Z");
  }
  const version = tag.slice(1);
  const requireMatch = (ok, file) => {
    if (!ok) throw new Error(file + " 与 " + tag + " 不一致或缺少发布内容");
  };
  const lock = JSON.parse(load("web/package-lock.json"));
  requireMatch(JSON.parse(load("web/package.json")).version === version, "web/package.json");
  requireMatch(lock.version === version && lock.packages[""].version === version, "web/package-lock.json");
  requireMatch(files.includes("README.md"), "README.md");
  for (const file of files.filter((name) => /^README(?:\.[\w-]+)?\.md$/.test(name))) {
    requireMatch(load(file).match(/\*\*(v\d+\.\d+\.\d+)\*\*/)?.[1] === tag, file);
  }
  function notes(file) {
    const first = load(file).split(/^## /m)[1] ?? "";
    const [heading, ...body] = first.split("\n");
    requireMatch(heading.trim().split(/\s+/)[0] === tag && body.join("\n").trim(), file);
    return body.join("\n").trim() + "\n";
  }

  notes("CHANGELOG.md");
  return notes("CHANGELOG.en.md");
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const tag = process.argv[2] ?? "v" + JSON.parse(read("web/package.json")).version;
  const body = check(tag);
  if (process.argv[3]) writeFileSync(process.argv[3], body);
  console.log("版本和变更记录已核对", tag);
}
