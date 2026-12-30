<!-- 入口摘要独立于实时列表读取，代理服务异常时管理员仍可查历史与故障。 -->
<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from "vue";
import { ChartLine, History, CircleCheck, ChevronLeft, ChevronRight, X, Activity } from "@lucide/vue";
import HealthChart from "./HealthChart.vue";
import { availability, current, duration, labels, reasons, results, stamp, tone, type HistoryReport, type Incident, type Series } from "./health";

const props = defineProps<{ request: (path:string, args?:object) => Promise<HistoryReport>; paused:boolean }>();
const periods = [{h:1,title:"1 小时"},{h:24,title:"24 小时"},{h:168,title:"7 天"},{h:720,title:"30 天"}];
const tab = ref<"chart"|"incidents"|"">("");
const hours = ref(24);
const mode = ref("");
const page = ref(0);
const summary = ref<HistoryReport>();
const data = ref<HistoryReport>();
const error = ref("");
const busy = ref(false);
const openAlerts = computed(() => summary.value?.series?.filter(s => !["ok","idle","pending"].includes(current(s,summary.value!))) || []);
let revision = 0;
let timer: ReturnType<typeof setInterval>;

// 切换范围和分页时只采用最后一次响应，避免慢请求覆盖用户刚选的结果。
async function refresh() {
  if (props.paused || document.hidden) return;
  const token = ++revision;
  busy.value = true;
  try {
    const [stats, detail] = await Promise.all([
      props.request("node-history", {action:"summary",hours:24}),
      tab.value ? props.request("node-history", {action:tab.value,hours:hours.value,mode:tab.value==="incidents"?mode.value:"",page:page.value}) : undefined,
    ]);
    if (token !== revision) return;
    summary.value = stats;
    data.value = detail;
    error.value = "";
    if (tab.value === "incidents" && detail && page.value && page.value * detail.pageSize >= detail.total) page.value = 0;
  } catch (e: any) {
    if (token !== revision) return;
    error.value = e.message || "节点监控暂不可用";
    summary.value = data.value = undefined;
  } finally {
    if (token === revision) busy.value = false;
  }
}
defineExpose({ refresh });
// 详情保持在节点面板内，点击当前标签可回到紧凑摘要。
function show(name: "chart"|"incidents") {
  tab.value = tab.value === name ? "" : name;
  page.value = 0;
}
// 对入口显示检查成功比例，对共享出口显示最近一次 HTTPS 结果。
function brief(s:Series, report:HistoryReport) {
  const code = current(s,report);
  if(code !== "ok") return reasons[code] || "未知";
  return s.port ? availability(s) : s.latest?.rttMs?.toFixed(1) + " ms";
}
// 采集停滞时不继续累加未观测的故障时长。
function outcome(v:Incident,r:HistoryReport) {
  if (v.end) return results[v.result];
  return r.to - v.last > r.stale ? "待确认" : "进行中";
}
// 使用最近一次确认的状态保守估算未结束事件。
function elapsed(v:Incident,r:HistoryReport) {
  const end = v.end || (r.to-v.last > r.stale ? v.last : r.to);
  return duration(Math.max(0,end-v.start));
}
// 展开详情时重新请求，后台标签和弹窗内暂停自动读取，不影响服务器采样。
watch([hours, mode], () => {page.value=0}, {flush:"sync"});
watch([tab,hours,mode,page], () => {data.value=undefined; refresh()});
watch(() => props.paused, paused => {if(!paused) refresh()});
// 首次展示以及重新回到本页时同步当前采集状态。
onMounted(() => {
  refresh();
  timer = setInterval(refresh,30000);
  document.addEventListener("visibilitychange",refresh);
});
// 离开控制台时丢弃未完成的异步结果并停止计时。
onUnmounted(() => {
  revision++;
  clearInterval(timer);
  document.removeEventListener("visibilitychange",refresh);
});
</script>
<template>
  <div class="monitor" :aria-busy="busy">
    <div class="topline">
      <div v-if="summary" class="summary">
        <span class="caption"><Activity/>24 小时可用率</span>
        <span v-for="s in summary.series" :key="s.port"
          :title="s.checks + ' 次检查，' + s.failed + ' 次失败，' + s.unknown + ' 次采集异常'">
          {{ labels[s.port] }} <b :class="tone(current(s,summary))">{{ brief(s,summary) }}</b>
        </span>
      </div>
      <p v-else-if="error" class="bad" role="alert">{{ error }} <button type="button" class="link" @click="refresh">重试</button></p>
      <p v-else>正在读取监控记录…</p>
      <div class="views">
        <button type="button" :aria-expanded="tab==='chart'" @click="show('chart')"><ChartLine/>延迟曲线</button>
        <button type="button" :aria-expanded="tab==='incidents'" @click="show('incidents')">
          <History/>故障记录 <span v-if="summary?.total" class="badge" :class="{bad:openAlerts.length}" title="近 24 小时的故障、提醒和采集记录">{{ summary.total }}</span>
        </button>
      </div>
    </div>
    <div v-if="tab" class="detail">
      <div class="controls">
        <div class="periods" aria-label="时间范围">
          <button type="button" v-for="p in periods" :key="p.h" @click="hours=p.h" :aria-pressed="hours===p.h">{{ p.title }}</button>
        </div>
        <select v-if="tab==='incidents'" v-model="mode" aria-label="按检查对象筛选">
          <option value="">全部检查</option>
          <option value="reality">Reality</option>
          <option value="ss">SS2022</option>
          <option value="egress">服务器出口</option>
        </select>
        <span v-if="summary?.series?.[0]?.latest" class="updated">每 30 秒检查 · 最近采样 {{ stamp(summary.series[0].latest.at,false) }}</span>
        <button class="icon close" type="button" aria-label="收起监控详情" @click="tab=''"><X/></button>
      </div>
      <p v-if="!data && !error" role="status">正在读取历史数据…</p>
      <HealthChart v-if="data && tab==='chart'" :data="data"/>
      <template v-if="data && tab==='incidents'">
        <div v-if="!data.total" class="empty"><CircleCheck/>所选时段暂无故障或提醒</div>
        <div v-for="v in data.incidents" class="event" :key="v.port+'-'+v.start">
          <div class="target">
            <strong>{{ labels[v.port] }}</strong>
            <span :class="tone(v.code)">{{ reasons[v.code] }}</span>
          </div>
          <div>
            <span>{{ stamp(v.start) }} 开始</span>
            <small>{{ v.end ? stamp(v.end) + " 结束" : "最近确认 " + stamp(v.last) }}</small>
          </div>
          <div>
            <span>{{ elapsed(v,data) }}</span>
            <small v-if="v.checks">{{ v.checks }} 次检查</small>
          </div>
          <b :class="!v.end ? tone(v.code) : v.result==='recovered' ? 'good' : 'muted'">{{ outcome(v,data) }}</b>
        </div>
        <div class="pager" v-if="data.total>data.pageSize">
          <span>共 {{ data.total }} 条</span>
          <button type="button" class="icon" aria-label="上一页" @click="page--" :disabled="!page"><ChevronLeft/></button>
          {{ page+1 }} / {{ Math.ceil(data.total/data.pageSize) }}
          <button type="button" class="icon" aria-label="下一页" @click="page++" :disabled="(page+1)*data.pageSize>=data.total"><ChevronRight/></button>
        </div>
        <p>连续同类异常合并为一条记录，显示首次发现和结束时间。延迟中位数达到 500 ms，或等待重传的连接达到 3 条且占比至少一半时，记录网络质量提醒。</p>
      </template>
      <details>
        <summary>监控范围与可用率计算</summary>
        <p>每 30 秒检查服务器本机的 TCP 建连和端口监听，SS2022 还检查 UDP 监听。可用率为成功次数占有效检查次数的比例，待机和缺测不计入。网络质量提醒计为入口可用。故障记录按钮上的数字统计近 24 小时的故障、提醒和采集异常。</p>
        <p>出口检查由服务器直连 www.gstatic.com/generate_204。它和本机端口检查都无法验证每位用户到服务器的公网链路、代理认证或各个目标网站。监控记录保留 30 天。</p>
        <p v-for="s in summary?.series" :key="s.port">{{ labels[s.port] }} · 近 24 小时 {{ s.checks }} 次有效检查，{{ s.failed }} 次失败，{{ s.unknown }} 次采集异常<span v-if="s.latest"> · 最新采样 {{ stamp(s.latest.at) }}</span></p>
      </details>
    </div>
  </div>
</template>

<style scoped>
/* 摘要常驻，图表与故障记录按需展开，适配管理页深浅色主题。 */
.monitor { --blue:#406bc4; --gold:#ac630c; --red:#bd383a; --soft:color-mix(in srgb,var(--muted) 6%,var(--card)); border-top:1px solid var(--line); padding:10px 20px; }
.topline,.summary,.summary span,.views,.controls,.periods,.pager,.empty { display:flex; align-items:center; gap:8px; }
.topline,.summary,.controls {flex-wrap:wrap}
.summary,.updated,.pager,.empty,p,details {color:var(--muted);font-size:12px}
.summary {gap:6px 18px}
.summary span {gap:5px}
.summary b {font-size:13px}
.caption svg,.empty svg,.good {color:var(--green)}
.warn {color:var(--gold)}
.bad {color:var(--red)}
.views {margin-left:auto; gap:6px}
.views button,.periods button {border:1px solid transparent; font-size:13px; min-height:32px; padding:5px 10px;gap:5px;}
.views button {border-color:var(--line)}
button[aria-expanded=true],button[aria-pressed=true] {background:var(--tint);color:var(--green)}
.views button[aria-expanded=true] {border-color:var(--green)}
.views svg,.caption svg {width:16px;height:16px;color:var(--green)}
.badge {border-radius:8px; background:var(--soft); font-size:12px; padding:0 5px;}
.detail {margin-top:10px; padding:14px 0 4px; border-top:1px solid var(--line)}
.controls {gap:8px 15px;margin-bottom:14px}
.periods {gap:2px}
.periods button {color:var(--muted); font-weight:500}
.periods button[aria-pressed=true] {color:var(--green);font-weight:600}
select {width:auto; height:32px; font-size:13px; padding:0 9px}
.updated {margin-left:auto}
.close {padding:4px}
.empty {margin:16px auto; padding:24px 10px; border-radius:9px; justify-content:center; background:var(--soft);font-size:14px;}
.event {display:grid;grid-template-columns:1.2fr 1.25fr 1fr auto;gap:10px;align-items:center; font-size:13px; border-top:1px solid var(--line);padding:11px 4px}
.event small,.target span {display:block; font-size:12px; margin-top:3px}
.event b {text-align:right}
.pager {justify-content:flex-end;gap:12px;margin:6px 0}
.pager button:disabled {cursor:default;opacity:.4}
details {margin-top:10px;}
summary {cursor:pointer;width:fit-content}
details p {margin-top:6px}
@media(prefers-color-scheme: dark){.monitor{--blue:#90b4ff;--gold:#ffbf69;--red:#ffa4a4}}
@media(max-width:740px){
  .monitor {padding:10px 14px}
  .summary {gap:5px 14px}
  .views {width:100%}
  .views button {flex:1;min-height:36px}
  .controls {gap:6px;}
  .updated {margin-left:0}
  .close {margin-left:auto}
  .event {grid-template-columns:1fr 1fr;gap:6px}
  .event>:nth-child(even) {text-align:right}
}
@media(max-width:520px){
  .summary {display:grid;width:100%;grid-template-columns:1fr 1fr;gap:6px 12px}
  .summary span {justify-content:space-between}
  .summary .caption {justify-content:flex-start}
  .periods {width:100%;justify-content:space-between}
  .periods button {padding:5px 7px; font-size:12px}
  .event {font-size:12px;grid-template-columns:1fr 1.42fr}
  .event small,.target span {font-size:11px}
  .updated {font-size:11px}
}
</style>
