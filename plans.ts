// 授权字段只使用秒和字节传输，管理表单中的日期采用浏览器本地时区。
export interface Terms {
  days: number;
  starts: number;
  until: number;
  cap: number;
  reset: string;
}
// 两种模式分别记住上限，空闲释放时间以秒计。
export interface Slots {
  mode: "connections" | "ip";
  maxIPs: number;
  perIP: number;
  idle: number;
}
export interface Occupancy {
  online: number;
  held: number;
  connections: number;
}
// 新组沿用按连接计数，切换为按 IP 时使用独立的初值。
export function defaultSlots(): Slots {
  return { mode: "connections", maxIPs: 10, perIP: 500, idle: 60 };
}
// 分享弹窗、文案与领取页统一展示当前的计数单位。
export function slotText(value: { slots?: Slots; connectionLimit: number }) {
  const s = value.slots;
  if (s?.mode !== "ip") return `最多 ${value.connectionLimit} 条并发连接`;
  return `最多 ${s.maxIPs} 个公网 IP，${s.perIP ? "每 IP 最多 " + s.perIP + " 条连接" : "单 IP 连接数不限"}`;
}
export interface Plan extends Terms {
  slots: Slots;
  state: string;
  up: number;
  down: number;
  activated: number;
  nextReset: number;
  paused: boolean;
  last: number;
  revision: number;
}
export interface Usage {
  total: { up: number; down: number };
  days: { date: string; up: number; down: number }[];
}

export const states: Record<string, string> = {
  pending: "未激活",
  active: "使用中",
  scheduled: "待生效",
  exhausted: "流量耗尽",
  expired: "已到期",
  paused: "已暂停",
  disabled: "已停用",
};
export const cycles: Record<string, string> = {
  none: "不重置",
  monthly: "每月 1 日",
  "30d": "每 30 天",
};
export const GB = 1_000_000_000;

// 将可编辑字段复制到草稿，防止取消弹窗后污染列表。
export function draft(p?: Terms): Terms {
  return {
    days: p?.days || 0,
    starts: p?.starts || 0,
    until: p?.until || 0,
    cap: p?.cap || 0,
    reset: p?.reset || "none",
  };
}
// 按十进制显示流量，保留小用量的实际单位。
export function bytes(n: number) {
  const units = ["B", "KB", "MB", "GB", "TB", "PB"];
  let i = 0;
  while (n >= 1000 && i < units.length - 1) {
    n /= 1000;
    i++;
  }
  return Number(n.toFixed(2)) + " " + units[i];
}
// 数字用于进度条，阈值以实际字节为准。
export function percent(p: Plan) {
  return p.cap ? Math.min(100, (100 * (p.up + p.down)) / p.cap) : 0;
}
// 表格中的时间与管理员所在的时区一致。
export function at(ts: number) {
  if (!ts) return "—";
  return new Date(ts * 1000).toLocaleString("zh-CN", {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}
// 显示授权期限与总额度，不显示管理员备注或已用流量。
export function describe(p: Terms) {
  if (!p) return "";
  let term = p.until ? "至 " + at(p.until) : p.days ? p.days + " 天" : "永久";
  if (p.starts) term = "从 " + at(p.starts) + " 起，" + term;
  else if (p.days) term = "首次兑换起 " + term;
  const quota = p.cap ? bytes(p.cap) : "流量不限";
  return (
    term +
    " · " +
    quota +
    (p.reset === "none" ? "" : " · " + cycles[p.reset] + "重置")
  );
}
// 到期不足一天时显示到分钟，已过期时保留原到期时间。
export function remaining(p: Plan, now: number) {
  if (p.starts > now) return "待生效";
  if (!p.until) return p.days ? "领取后 " + p.days + " 天" : "永久";
  const seconds = p.until - now;
  if (seconds <= 0) return "已到期";
  return (
    "剩余 " +
    (seconds >= 86400
      ? Math.ceil(seconds / 86400) + " 天"
      : seconds >= 3600
        ? Math.ceil(seconds / 3600) + " 小时"
        : Math.ceil(seconds / 60) + " 分钟")
  );
}
// 日期输入框按本地时区回显，保留精确到秒的授权边界。
export function localInput(ts: number) {
  if (!ts) return "";
  const d = new Date(ts * 1000);
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000)
    .toISOString()
    .slice(0, 19);
}
// 将本地时间转换成服务器通用的 Unix 时间戳。
export function stamp(value: string) {
  return value ? Math.floor(new Date(value).getTime() / 1000) : 0;
}
