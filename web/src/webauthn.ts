// Passkey：服务器给的选项里二进制字段是 base64url 字符串，交给浏览器前换成 ArrayBuffer；
// 浏览器返回的凭据再把 ArrayBuffer 换回 base64url，序列化成 JSON 提交。
import { ApiError } from "./api";
import { t } from "./i18n";

export function b64uToBuf(s: string): ArrayBuffer {
  const b64 = s.replace(/-/g, "+").replace(/_/g, "/") + "===".slice((s.length + 3) % 4);
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out.buffer;
}

export function bufToB64u(b: ArrayBuffer | ArrayBufferView | null | undefined): string {
  if (!b) return "";
  const u = b instanceof ArrayBuffer ? new Uint8Array(b) : new Uint8Array(b.buffer, b.byteOffset, b.byteLength);
  let s = "";
  for (let i = 0; i < u.length; i++) s += String.fromCharCode(u[i]);
  return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

export function passkeySupported(): boolean {
  return typeof window !== "undefined" && !!window.PublicKeyCredential && !!navigator.credentials;
}

/** 服务器返回的 options 可能是 {publicKey:{…}}，也可能直接是 publicKey 本身。 */
function publicKeyOf(options: any): any {
  return options?.publicKey ?? options;
}

function convertCreds(list: any[] | undefined) {
  return list?.map((c) => ({ ...c, id: b64uToBuf(c.id) }));
}

function wrap(e: unknown): never {
  if (e instanceof DOMException && (e.name === "NotAllowedError" || e.name === "AbortError")) throw new ApiError(0, "aborted", t("已取消"));
  throw new ApiError(0, "webauthn", t("Passkey 验证失败：{err}", { err: e instanceof Error ? e.message : String(e) }));
}

/** 用 Passkey 登录：返回可以直接提交给服务器的凭据 JSON。 */
export async function getAssertion(options: any): Promise<unknown> {
  const pk = publicKeyOf(options);
  const publicKey: PublicKeyCredentialRequestOptions = {
    ...pk,
    challenge: b64uToBuf(pk.challenge),
    allowCredentials: convertCreds(pk.allowCredentials),
  };
  let cred: PublicKeyCredential;
  try {
    cred = (await navigator.credentials.get({ publicKey, mediation: options?.mediation })) as PublicKeyCredential;
  } catch (e) { wrap(e); }
  if (!cred) throw new ApiError(0, "aborted", t("已取消"));
  const r = cred.response as AuthenticatorAssertionResponse;
  return {
    id: cred.id, rawId: bufToB64u(cred.rawId), type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      clientDataJSON: bufToB64u(r.clientDataJSON),
      authenticatorData: bufToB64u(r.authenticatorData),
      signature: bufToB64u(r.signature),
      userHandle: r.userHandle ? bufToB64u(r.userHandle) : undefined,
    },
  };
}

/** 添加 Passkey：返回可以直接提交给服务器的凭据 JSON。 */
export async function createCredential(options: any): Promise<unknown> {
  const pk = publicKeyOf(options);
  const publicKey: PublicKeyCredentialCreationOptions = {
    ...pk,
    challenge: b64uToBuf(pk.challenge),
    user: { ...pk.user, id: b64uToBuf(pk.user.id) },
    excludeCredentials: convertCreds(pk.excludeCredentials),
  };
  let cred: PublicKeyCredential;
  try {
    cred = (await navigator.credentials.create({ publicKey })) as PublicKeyCredential;
  } catch (e) { wrap(e); }
  if (!cred) throw new ApiError(0, "aborted", t("已取消"));
  const r = cred.response as AuthenticatorAttestationResponse;
  return {
    id: cred.id, rawId: bufToB64u(cred.rawId), type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      clientDataJSON: bufToB64u(r.clientDataJSON),
      attestationObject: bufToB64u(r.attestationObject),
      transports: typeof r.getTransports === "function" ? r.getTransports() : undefined,
    },
  };
}
