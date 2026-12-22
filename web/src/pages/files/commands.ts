// 命令行下载：把文件名和地址写成能直接粘进终端的命令，或者 aria2 的输入文件。文件名来自存储，一律当成不可信的内容处理。
import type { FileLink } from "../../api";

/** 单引号里的内容 shell 原样使用，单引号本身要拆开写。 */
export const sh = (s: string) => "'" + s.replace(/'/g, "'\\''") + "'";

/** 存到本机的相对路径：换行这类控制字符换掉，不往上级目录走。 */
export const localPath = (name: string) => name.replace(/[\u0000-\u001f\u007f\u2028\u2029]/g, "_").split("/").map((x) => (x === "." || x === ".." || !x ? "_" : x)).join("/");

const lengths: Record<string, number> = { sha256: 64, sha1: 40, md5: 32 };
/** 能拿来核对的校验值，最可靠的那种在前。 */
export function bestHash(f: FileLink): { algo: "sha256" | "sha1" | "md5"; value: string } | null {
  for (const algo of ["sha256", "sha1", "md5"] as const) {
    const value = (f.hashes?.[algo] ?? "").toLowerCase();
    if (value.length === lengths[algo] && /^[0-9a-f]+$/.test(value)) return { algo, value };
  }
  return null;
}

export type Tool = "curl" | "wget" | "aria2c";

/** 下载一个文件的命令；断了再运行一次会接着下。 */
export function command(tool: Tool, f: FileLink, origin: string): string {
  const out = localPath(f.name.split("/").pop()!), url = sh(origin + f.url);
  const h = bestHash(f);
  // 名字以 - 开头时会被当成选项
  const name = sh(out.startsWith("-") ? "./" + out : out);
  if (tool === "curl") return `curl -fL -C - -o ${name} ${url}`;
  if (tool === "wget") return `wget -c -O ${name} ${url}`;
  return `aria2c -c ${h ? `--checksum=${aria2Hash(h)} ` : ""}-o ${name} ${url}`;
}

/** 核对下载好的文件（aria2c 自己会核对）。 */
export function verify(f: FileLink): string | null {
  const h = bestHash(f);
  return h && `printf '%s\\n' ${sh(h.value + "  " + localPath(f.name.split("/").pop()!))} | ${h.algo}sum -c -`;
}

const aria2Hash = (h: { algo: string; value: string }) => h.algo.replace("sha", "sha-") + "=" + h.value;

/** aria2 的输入文件：一行地址，下面缩进的是它的选项。 */
export function aria2Input(files: FileLink[], origin: string): string {
  return files.map((f) => {
    const h = bestHash(f);
    return origin + f.url + "\n  out=" + localPath(f.name) + "\n" + (h ? "  checksum=" + aria2Hash(h) + "\n" : "");
  }).join("");
}
