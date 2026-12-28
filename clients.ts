// 前端选项和使用说明，协议地址由服务端按授权范围签发。
export const clients: Record<string, string> = {
  auto: "自动识别",
  windows: "Windows · Clash Verge",
  mac: "macOS · Clash Verge",
  android: "Android · Clash Meta",
  v2rayng: "Android · v2rayNG",
  ios: "iPhone · Shadowrocket",
  stash: "iPhone · Stash",
  generic: "通用 · 节点链接",
};
export const devices = [
  { title: "自动", ids: ["auto"] },
  { title: "Windows", ids: ["windows"] },
  { title: "macOS", ids: ["mac"] },
  { title: "Android", ids: ["android", "v2rayng"] },
  { title: "iPhone", ids: ["ios", "stash"] },
  { title: "通用", ids: ["generic"] },
];
const verge = "Clash Verge → 订阅 → 粘贴地址 → 导入";
export const guide: Record<string, string> = {
  windows: verge,
  mac: verge,
  android: "Clash Meta → 配置 → ＋ → 从二维码导入",
  v2rayng: "v2rayNG → ＋ → 扫描二维码，随后更新订阅",
  ios: "Shadowrocket → 扫码添加订阅，或用 Subscribe 粘贴地址",
  stash: "Stash → 配置 → 从 URL 下载",
  generic: "可导入明文节点列表，或单独复制节点链接",
};
// 分享文案只附可复制的网址，避免要求接收人扫描一张没有附带的图片。
export const linkGuide: Record<string, string> = {
  ...guide,
  android:
    "Clash Meta → 配置 → ＋ → 从 URL 导入，粘贴地址并保存。若提示 EOF 请暂停原代理",
  v2rayng: "在 v2rayNG 的订阅分组中添加地址并更新订阅",
  ios: "在 Shadowrocket 添加 Subscribe 类型的订阅并粘贴地址",
  generic: "将链接粘贴到支持明文节点列表的客户端导入",
};
// 从设备与操作系统区分默认客户端，用户可自行改选。
export function detect() {
  const ua = navigator.userAgent;
  if (/Android/i.test(ua)) return "android";
  if (
    /iPhone|iPad/i.test(ua) ||
    (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1)
  )
    return "ios";
  return /Mac/i.test(ua) ? "mac" : "windows";
}
// 提示临时地址不能作为长期订阅反复刷新。
export function directHint(id: string) {
  if (id === "android")
    return "扫码后点保存。遇到 EOF 请暂停原代理。节点会自动更新。";
  if (id === "mac" || id === "windows")
    return "粘贴临时链接或在本机一键导入。节点会自动更新，请关闭整份配置的定时刷新。";
  if (id === "generic")
    return "临时链接返回标准节点文本。也可生成单条节点码，凭据会一直有效，直到重置或停用。";
  return "请在有效期内完成首次拉取。需要长期更新时，请选择网页领取个人订阅。";
}
// 返回当前客户端使用的离线文件格式。
export function fileType(id: string) {
  return ["ios", "v2rayng", "generic"].includes(id) ? "TXT" : "YAML";
}
