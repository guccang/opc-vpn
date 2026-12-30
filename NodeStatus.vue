<!-- 管理首页统一展示订阅节点。节点延迟由服务端汇总，管理页请求耗时单独测量。 -->
<script setup lang="ts">
import { onMounted, onUnmounted, ref } from "vue";
import { Activity, ChevronDown, CircleHelp, RefreshCw, Server } from "@lucide/vue";
import NodeHealth from "./NodeHealth.vue";

interface Line {
  name: "Reality" | "SS2022";
  port: number;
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
  request: (path: string, data?: object) => Promise<any>;
  paused: boolean;
}>();
const locationHost = location.hostname;
const report = ref<Report>();
const error = ref("");
const loading = ref(false);
const open = ref(true);
const help = ref(false);
const webMs = ref<number | null>(null);
const health = ref<InstanceType<typeof NodeHealth>>();

// 无有效授权时节点按需待机。SS2022 还需检查 UDP 监听。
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
// 手动刷新只重新读取服务端已采集的数据，不改变定时检查频率。
function refreshAll() {
  refresh();
  health.value?.refresh();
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
  <section class="panel node-status" aria-label="节点">
    <div class="status-head">
      <button class="status-toggle" type="button" @click="toggle" :aria-expanded="open" aria-controls="deployed-lines">
        <Server />节点<ChevronDown class="fold" :class="{ folded: !open }" />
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
        <button type="button" class="link" aria-label="刷新节点状态" :disabled="loading" @click="refreshAll">
          <RefreshCw :class="{ rotating: loading }" />刷新
        </button>
      </div>
    </div>
    <div id="deployed-lines" v-show="open" :aria-busy="loading">
      <div class="legend" v-if="help">
        <p>每 15 秒更新。节点延迟取该端口外部 TCP 连接往返时间的中位数，每条连接算一个样本。超过 60 秒未收到确认或正在等待重传的连接不参与计算。</p>
        <p>监听中表示服务已绑定端口。客户端到节点的实际体验还受当地网络、握手及目标网站影响。没有新样本时标注上次采样时间，最多保留 10 分钟。</p>
        <p>没有生效授权的节点可进入待机。TCP 连接数包含正在进行代理握手的连接，不含 UDP 会话。管理页往返单独测量。</p>
      </div>
      <p v-if="error" class="notice err" role="alert">{{ error }}，可点刷新重试。</p>
      <div v-else-if="report" class="node-list" role="table" aria-label="节点状态">
        <div class="labels" role="row">
          <span role="columnheader">名称</span>
          <span role="columnheader" class="port">端口 · 协议</span>
          <span role="columnheader" class="status-label">状态</span>
          <span role="columnheader" class="count">TCP 连接</span>
          <span role="columnheader" class="delay">节点延迟</span>
        </div>
        <div class="line" v-for="n in report.items" :key="n.port" role="row">
          <b role="rowheader">{{ n.name }}</b>
          <span role="cell" class="port">{{ n.port }} · {{ n.name === "Reality" ? "TCP" : "TCP / UDP" }}</span>
          <span role="cell" class="state" :class="{ ok: state(n) === '监听中', off: state(n) === '待机' }">{{ state(n) }}</span>
          <div class="count" role="cell">
            <b>{{ n.connections }}</b>
            <small v-if="n.backoff" class="retry">{{ n.backoff }} 条待重传</small>
          </div>
          <div class="delay" role="cell">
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
      </div>
      <p v-else class="notice" role="status">正在读取节点状态…</p>
      <NodeHealth ref="health" :request="request" :paused="paused || !open" />
    </div>
  </section>
</template>

<style scoped>
/* 所有节点共用一套表头。窄屏把端口和状态排在名称附近，保留连接数与延迟。 */
.node-status { margin-bottom: 16px; font-variant-numeric: tabular-nums; }
.status-head, .tools, strong, .state { display: flex; align-items: center; }
.status-head { gap: 12px; flex-wrap: wrap; padding: 12px 20px; min-height: 53px; }
.status-toggle { color: inherit; border: 0; min-height: 28px; padding: 0; font-size: 16px; }
.status-toggle svg { color: var(--green); }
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
.node-list { padding: 12px 20px 4px; border-top: 1px solid var(--line); }
.labels, .line { display: grid; align-items: center; grid-template-columns: 1fr 1.35fr 1fr .85fr 1.15fr; gap: 8px; }
.labels { font-size: 12px; }
.line .port { font-size: 13px; color: var(--muted); }
.count, .delay { text-align: right; }
.line { padding: 9px 0; font-size: 14px; min-height: 60px; }
.line + .line { border-top: 1px solid var(--line); }
.state { gap: 5px; font-size: 13px; color: #bc3838; }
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
@media (max-width: 740px) {
  .node-status { margin-bottom: 12px; }
  .status-head { padding: 10px 14px; column-gap: 8px; row-gap: 4px; }
  .tools { width: 100%; gap: 6px; }
  .tools .icon { margin-left: auto; }
  .node-list { padding: 10px 14px 3px; }
  .labels, .line { gap: 4px; }
  .line { min-height: 56px; padding: 7px 0; }
  strong { font-size: 15px; }
  strong svg { display: none; }
  .retry { font-size: 11px; }
}
@media (max-width: 580px) {
  .labels, .line { grid-template-columns: 56px minmax(64px, 1fr) .9fr 1.2fr; gap: 0 4px; }
  .labels > :first-child, .line .port { grid-column: 1 / 3; }
  .labels .port, .labels .status-label { position: absolute; clip-path: inset(50%); }
  .line .port { grid-row: 2; font-size: 12px; }
  .line .state { grid-column: 2; grid-row: 1; gap: 3px; font-size: 12px; }
  .line .count { grid-column: 3; grid-row: 1 / 3; }
  .line .delay { grid-column: 4; grid-row: 1 / 3; }
}
@media (max-width: 430px) {
  .time { display: none; }
  .line > b { font-size: 13px; }
  .labels span, .line .port, .line .state, small { font-size: 11px; }
}
</style>
