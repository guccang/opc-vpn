// 节点监控接口类型及展示规则。0 只表示服务器出口测试，不能当作节点端口。
export interface Point {
  at: number;
  rttMs: number | null;
  peakMs: number | null;
  samples: number;
  checks: number;
  failed: number;
  warnings: number;
  unknown: number;
}
export interface Series {
  port: number;
  latest: { at: number; code: string; rttMs: number | null; connections: number; backoff: number } | null;
  checks: number;
  failed: number;
  warnings: number;
  unknown: number;
  points?: Point[];
}
export interface Incident {
  port: number;
  code: string;
  start: number;
  end: number;
  last: number;
  result: string;
  checks: number;
}
export interface HistoryReport {
  from: number;
  to: number;
  step: number;
  stale: number;
  series: Series[] | null;
  incidents: Incident[];
  total: number;
  pageSize: number;
}

export const labels: Record<number, string> = { 9443: "Reality", 8389: "SS2022", 0: "服务器出口" };
export const reasons: Record<string, string> = {
  ok: "正常", idle: "待机", unknown: "采集失败", stale: "采集超时", pending: "等待采样",
  tcp_missing: "TCP 未监听", udp_missing: "UDP 未监听", tcp_failed: "本机连接失败",
  tcp_timeout: "本机连接超时", slow: "客户端延迟偏高", loss: "重传连接偏多",
  gap: "监控中断", https_timeout: "HTTPS 请求超时", https_failed: "HTTPS 请求失败",
  https_status: "测速地址未返回 204",
};
export const results: Record<string, string> = {
  recovered: "已恢复", changed: "状态变化", idle: "转为待机", interrupted: "观测中断", resumed: "采集恢复",
};

// 未观测或休眠不能显示为可用。检查失败时即使比例极低也不四舍五入为 100%。
export function availability(s: Series) {
  if (!s.checks) return "—";
  if (!s.failed) return "100%";
  if (s.failed === s.checks) return "0%";
  const pct = 100 * (s.checks - s.failed) / s.checks;
  return pct > 99.99 ? ">99.99%" : pct < 0.01 ? "<0.01%" : Number(pct.toFixed(2)) + "%";
}

// 过期样本不当作当前状态显示。
export function current(s: Series, report: HistoryReport) {
  if (!s.latest) return "pending";
  return report.to - s.latest.at > report.stale ? "stale" : s.latest.code;
}

// 告警和采集中断使用独立于故障的视觉提示。
export function tone(code: string) {
  if (code === "ok") return "good";
  if (["idle", "pending"].includes(code)) return "muted";
  return ["slow", "loss", "unknown", "gap", "stale"].includes(code) ? "warn" : "bad";
}

// 时间按管理员浏览器所在时区显示，记录精确到秒。
export function stamp(sec: number, date = true) {
  const d = new Date(sec * 1000);
  const day = date ? (d.getMonth()+1) + "/" + d.getDate() + " " : "";
  return day + d.toLocaleTimeString("zh-CN", { hour12: false });
}

// 只显示已经观测到的时长，避免将缺采时段误算为持续故障。
export function duration(sec: number) {
  if (sec < 60) return sec + " 秒";
  if (sec < 3600) return Math.floor(sec / 60) + " 分 " + (sec % 60) + " 秒";
  return Math.floor(sec / 3600) + " 小时 " + Math.floor(sec % 3600 / 60) + " 分";
}
