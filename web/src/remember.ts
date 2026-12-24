// 上次读到的东西：再打开同一页时先照着画，不用从空的开始、读到了再换。只放在内存里，不写进浏览器的存储。
// 只用来画：保存、删除这类会留下结果的动作，要等这一次读到的。
const kept = new Map<string, unknown>();

export const recall = <T>(key: string) => kept.get(key) as T | undefined;
export const remember = (key: string, v: unknown) => { kept.set(key, v); };

/** 退出登录、换人时清掉，不会看到上一个人的。 */
export const forgetAll = () => kept.clear();
