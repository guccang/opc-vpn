<!-- 管理首页按用途展示线路状态。节点延迟由服务端汇总，管理页请求耗时单独测量。 -->
<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from "vue";
import { Activity, ChevronDown, CircleHelp, RefreshCw, Server, UserRound, Users } from "@lucide/vue";

interface Line {
  name: "Reality" | "SS2022";
  port: number;
  scope: "guest" | "owner";
  expected: boolean;
  tcp: boolean;
  udp: boolean;
  connections: number;
  backoff: number;
  samples: number;
  rttMs: number | null;
  sampledAt: number;
}
interface Report {
  host: string;
  checkedAt: number;
  items: Line[];
}
const props = defineProps<{
  request: (path: string) => Promise<Report>;
  paused: boolean;
}>();
const locationHost = location.hostname;
const report = ref<Report>();
const error = ref("");
const loading = ref(false);
const open = ref(true);
const help = ref(false);
const webMs = ref<number | null>(null);
const groups = computed(() => [
  { title: "访客节点", icon: Users, lines: report.value?.items.filter(n => n.scope === "guest") || [] },
  { title: "自用节点", icon: UserRound, lines: report.value?.items.filter(n => n.scope === "owner") || [] },
].filter(g => g.lines.length));

// 无有效授权时访客引擎按需待机。SS2022 还需检查 UDP 监听。
function state(n: Line) {
  if (!n.tcp && !n.udp && !n.expected) return "待机";
  if (!n.tcp) return n.udp ? "TCP 未监听" : "未监听";
  if (n.name === "SS2022" && !n.udp) return "UDP 未监听";
  return "监听中";
}
// 按浏览器时区显示服务器采集时间，旧样本始终携带原时间。
function clock(seconds: number) {
  return new Date(seconds * 1000).toLocaleTimeString("zh-CN", { hour12: false });
}
// 通过独立的同源 HEAD 请求显示本机到管理页的耗时，包含实际网络及 Web 处理。
async function measureWeb() {
  const start = performance.now();
  try {
    const res = await fetch("/admin", { method: "HEAD", cache: "no-store", signal: AbortSignal.timeout(4500) });
    return res.ok ? Math.max(1, Math.round(performance.now() - start)) : null;
  } catch {
    return null;
  }
}
// 刷新失败时不沿用正常状态。节点列表和网页往返分开更新。
async function refresh() {
  if (loading.value || props.paused) return;
  loading.value = true;
  const web = measureWeb();
  try {
    report.value = await props.request("nodes");
    error.value = "";
  } catch (e: any) {
    error.value = e.message || "节点状态暂不可用";
    report.value = undefined;
  } finally {
    webMs.value = await web;
    loading.value = false;
  }
}
// 对话框、后台标签页和收起状态不轮询。
function poll() {
  if (!document.hidden && open.value) refresh();
}
// 展开时获取最新数据，避免显示关页前的旧读数。
function toggle() {
  open.value = !open.value;
  if (open.value) refresh();
}
let timer: ReturnType<typeof setInterval>;
// 首次进入管理页就加载，之后按可见性自动更新。
onMounted(() => {
  refresh();
  timer = setInterval(poll, 15000);
  document.addEventListener("visibilitychange", poll);
});
// 退出登录时清理刷新任务。
onUnmounted(() => {
  clearInterval(timer);
  document.removeEventListener("visibilitychange", poll);
});
</script>

<template>
  <section class="panel node-status" aria-label="已部署节点">
    <div class="status-head">
      <button class="status-toggle" type="button" @click="toggle" :aria-expanded="open" aria-controls="deployed-lines">
        <Server />已部署节点<ChevronDown class="fold" :class="{ folded: !open }" />
      </button>
      <span class="host">{{ report?.host || locationHost }}</span>
      <div class="tools" v-if="open">
        <span class="baseline" title="浏览器访问管理网页的 HTTP 请求耗时，含网页处理时间">
          管理页往返 <b>{{ webMs === null ? "—" : webMs + " ms" }}</b>
        </span>
        <span class="time" v-if="report">{{ clock(report.checkedAt) }} 更新</span>
        <button type="button" class="icon" aria-label="延迟说明" title="延迟说明" :aria-expanded="help" @click="help = !help">
          <CircleHelp />
        </button>
        <button type="button" class="link" aria-label="刷新节点状态" :disabled="loading" @click="refresh">
          <RefreshCw :class="{ rotating: loading }" />刷新
        </button>
      </div>
    </div>
    <div id="deployed-lines" v-show="open" :aria-busy="loading">
      <div class="legend" v-if="help">
        <p>每 15 秒更新。节点延迟取该端口外部 TCP 连接往返时间的中位数，每条连接算一个样本。超过 60 秒未收到确认或正在等待重传的连接不参与计算。</p>
        <p>监听中表示服务已绑定端口。客户端到节点的实际体验还受当地网络、握手及目标网站影响。没有新样本时标注上次采样时间，最多保留 10 分钟。</p>
        <p>访客节点无有效授权时可待机。连接数为端口的 TCP 连接数，含握手中的代理请求，不含 UDP 会话。管理页往返单独测量。</p>
      </div>
      <p v-if="error" class="notice err" role="alert">{{ error }}，可点刷新重试。</p>
      <div v-else-if="report" class="node-groups">
        <section v-for="g in groups" :key="g.title" class="node-group" :aria-label="g.title">
          <div class="labels">
            <h3><component :is="g.icon" />{{ g.title }}</h3>
            <span>TCP 连接</span>
            <span>节点延迟</span>
          </div>
          <div class="line" v-for="n in g.lines" :key="n.port">
            <div class="identity">
              <div class="name">
                <b>{{ n.name }}</b>
                <span class="state" :class="{ ok: state(n) === '监听中', off: state(n) === '待机' }">{{ state(n) }}</span>
              </div>
              <small>{{ n.port }} · {{ n.name === "Reality" ? "TCP" : "TCP / UDP" }}</small>
            </div>
            <div class="count">
              <b>{{ n.connections }}</b>
              <small v-if="n.backoff" class="retry">{{ n.backoff }} 条待重传</small>
            </div>
            <div class="delay">
              <template v-if="n.rttMs !== null">
                <strong :class="{ previous: !n.samples }">
                  <Activity v-if="n.samples" />{{ n.rttMs }} <span>ms</span>
                </strong>
                <small>{{ n.samples ? n.samples + " 个样本" : "上次 " + clock(n.sampledAt) }}</small>
              </template>
              <template v-else>
                <span aria-hidden="true">—</span>
                <small>{{ !n.tcp ? "无数据" : n.connections ? "暂无样本" : "等待连接" }}</small>
              </template>
            </div>
          </div>
        </section>
      </div>
      <p v-else class="notice" role="status">正在读取已部署节点…</p>
    </div>
  </section>
</template>

<style scoped>
/* 桌面端并列比较两类线路，窄屏改为纵向，端口与状态始终可见。 */
.node-status { margin-bottom: 16px; font-variant-numeric: tabular-nums; }
.status-head, .tools, .name, h3, strong, .state { display: flex; align-items: center; }
.status-head { gap: 12px; flex-wrap: wrap; padding: 12px 20px; min-height: 53px; }
.status-toggle { color: inherit; border: 0; min-height: 28px; padding: 0; font-size: 16px; }
.status-toggle svg, h3 svg { color: var(--green); }
.status-toggle .fold { color: var(--muted); width: 15px; transition: transform .2s; }
.folded { transform: rotate(-90deg); }
.host, .tools, .labels, .delay > span { color: var(--muted); }
.host { font-size: 13px; letter-spacing: .3px; }
.tools { margin-left: auto; gap: 10px; font-size: 12px; }
.baseline b { font-weight: 600; }
.time { border-left: 1px solid var(--line); padding-left: 12px; }
.tools button { padding: 4px; font-size: 13px; gap: 5px; }
.tools svg { width: 16px; height: 16px; }
.legend { background: var(--tint); padding: 10px 16px; }
.legend p, .notice { font-size: 13px; }
.notice { padding: 12px 20px; }
.node-groups { display: grid; grid-template-columns: repeat(auto-fit,minmax(min(430px,100%),1fr)); border-top: 1px solid var(--line); }
.node-group { padding: 12px 21px 5px; }
.node-group + .node-group { border-left: 1px solid var(--line); }
.labels, .line { display: grid; align-items: center; grid-template-columns: 1.25fr .72fr .93fr; gap: 8px; }
.labels { font-size: 12px; }
.labels h3 { font-size: 13px; gap: 6px; font-weight: 600; }
h3 svg { width: 15px; }
.labels span, .count, .delay { text-align: right; }
.line { padding: 9px 0; font-size: 14px; min-height: 63px; }
.line + .line { border-top: 1px solid var(--line); }
.name { gap: 9px; flex-wrap: wrap; }
.state { gap: 4px; font-size: 12px; color: #bc3838; }
.state.ok, strong { color: var(--green); }
.state.off, strong.previous { color: var(--muted); }
.state::before { content: ""; border-radius: 50%; height: 6px; width: 6px; background: currentColor; }
small { display: block; font-size: 12px; line-height: 1.55; }
.retry { color: #a4600a; }
strong { justify-content: flex-end; font-size: 17px; gap: 4px; line-height: 1.34; }
strong span { font-size: 12px; font-weight: 500; }
strong svg { width: 16px; }
@media (prefers-color-scheme: dark) {
  .retry { color: #ffce83; }
  .state:not(.ok):not(.off) { color: #ffa5a5; }
}
@media (prefers-reduced-motion: no-preference) {
  .rotating { animation: rotate 1s linear infinite; }
  @keyframes rotate { to { transform: rotate(360deg); } }
}
@media (max-width: 940px) {
  .node-groups { grid-template-columns: 1fr; }
  .node-group + .node-group { border-left: 0; border-top: 1px solid var(--line); }
}
@media (max-width: 740px) {
  .node-status { margin-bottom: 12px; }
  .status-head { padding: 10px 14px; column-gap: 8px; row-gap: 4px; }
  .tools { width: 100%; gap: 6px; }
  .tools .icon { margin-left: auto; }
  .node-group { padding: 10px 14px 3px; }
  .labels, .line { grid-template-columns: minmax(120px,1.35fr) .65fr 1fr; gap: 4px; }
  .line { min-height: 56px; padding: 7px 0; }
  .name { gap: 4px; }
  strong { font-size: 15px; }
  strong svg { display: none; }
  .retry { font-size: 11px; }
}
@media (max-width: 430px) {
  .time { display: none; }
  .name b { font-size: 13px; }
  .state { font-size: 11px; }
  .labels span, small { font-size: 11px; }
}
</style>
