<!-- 共享组的历史来源按需加载，离开当前标签即销毁明细，不把地址写入网址或本地缓存。 -->
<script setup lang="ts">
import { onMounted, ref } from "vue";
import { ArrowDown, ArrowLeft, ArrowUp, ChevronRight, RefreshCw, Search } from "@lucide/vue";
import { bytes } from "./plans";

interface Traffic {
  up: number;
  down: number;
}
interface Report {
  today: string;
  earliest: string;
  since: string;
  from: string;
  to: string;
  address: string;
  sampled: boolean;
  total: Traffic;
  count: number;
  pageSize: number;
  items: (Traffic & { address: string })[];
  days: (Traffic & { date: string })[];
}
const props = defineProps<{
  id: number;
  request: (path: string, data: Record<string, unknown>) => Promise<Report>;
}>();
const periods = [
  { days: 1, title: "今天" },
  { days: 7, title: "近 7 天" },
  { days: 30, title: "近 30 天" },
  { days: 90, title: "近 90 天" },
  { days: 0, title: "按日期" },
];
const span = ref(7);
const date = ref("");
const page = ref(0);
const query = ref("");
const selected = ref("");
const report = ref<Report>();
const loading = ref(false);
const error = ref("");
let requestID = 0;

// 同一来源的两条线路和多个连接合计，排序和占比均按实际字节计算。
function sum(row: Traffic) {
  return row.up + row.down;
}
// 分母是当前范围的全部来源，翻页不影响占比。
function share(row: Traffic, total: Traffic) {
  return sum(total) ? (sum(row) * 100) / sum(total) : 0;
}
// 只接受最后一次请求的结果，快速切换日期时不展示上一份数据。
async function load() {
  const current = ++requestID;
  loading.value = true;
  error.value = "";
  try {
    const result = await props.request("ip-history", {
      id: props.id,
      days: span.value,
      date: span.value ? "" : date.value,
      page: selected.value ? 0 : page.value,
      address: selected.value,
    });
    if (current !== requestID) return;
    report.value = result;
    if (result.address) selected.value = result.address;
    if (!date.value) date.value = result.today;
  } catch (e: any) {
    if (current === requestID) error.value = e.message || "查询失败，请重试";
  } finally {
    if (current === requestID) loading.value = false;
  }
}
// 切换周期时保留当前来源，新范围从第一页开始。
function changePeriod(days: number) {
  span.value = days;
  page.value = 0;
  if (!days && !date.value) date.value = report.value?.today || "";
  if (days || date.value) load();
}
// 支持点选排名和精确输入地址。返回时保留原来的排名页码。
function inspect(address: string) {
  selected.value = address.trim();
  query.value = "";
  load();
}
// 排名由服务端分页，不把其他页面的来源发送给浏览器。
function turn(step: number) {
  page.value = Math.max(0, page.value + step);
  load();
}
onMounted(load);
</script>

<template>
  <section class="ip-history" :aria-busy="loading" aria-label="公网 IP 用量">
    <div class="ranges">
      <button v-for="p in periods" :key="p.days" type="button"
        :aria-pressed="span === p.days" :class="{ chosen: span === p.days }"
        @click="changePeriod(p.days)">{{ p.title }}</button>
    </div>
    <input v-if="!span" v-model="date" type="date" aria-label="统计日期（北京时间）"
      :min="report?.earliest" :max="report?.today" @change="changePeriod(0)" />
    <div v-if="!selected" class="lookup">
      <input v-model="query" placeholder="输入完整公网 IP 查看每日用量" aria-label="查询公网 IP"
        maxlength="45" autocomplete="off" spellcheck="false" autocapitalize="none"
        @keydown.enter.prevent="query.trim() && inspect(query)" />
      <button type="button" class="icon" aria-label="查询每日用量"
        :disabled="!query.trim()" @click="inspect(query)"><Search /></button>
    </div>
    <div v-else class="back">
      <button type="button" class="link" @click="inspect('')"><ArrowLeft />返回排行</button>
      <strong>{{ selected }}</strong>
    </div>
    <p v-if="loading" class="empty-history" role="status">正在读取用量…</p>
    <div v-else-if="error" role="alert">
      <p class="err">{{ error }}</p>
      <button type="button" class="link" @click="load">重新查询</button>
    </div>
    <template v-else-if="report">
      <div class="period">
        <span>{{ report.from }}<template v-if="report.from !== report.to"> 至 {{ report.to }}</template> · 北京时间</span>
        <button type="button" class="link" aria-label="刷新 IP 流量" @click="load"><RefreshCw />刷新</button>
      </div>
      <div class="usage-box">
        <div class="usage-top">
          <span>{{ report.address ? "该 IP 合计" : report.count + " 个 IP 合计" }}</span>
          <b>{{ bytes(sum(report.total)) }}</b>
        </div>
        <div class="directions">
          <span><ArrowUp />上传 {{ bytes(report.total.up) }}</span>
          <span><ArrowDown />下载 {{ bytes(report.total.down) }}</span>
        </div>
      </div>
      <template v-if="report.address">
        <h3>每日用量</h3>
        <div v-if="report.days.length" class="history-scroll">
          <table aria-label="按北京时间统计的每日用量">
            <thead><tr><th>日期</th><th>上传</th><th>下载</th><th>合计</th></tr></thead>
            <tbody>
              <tr v-for="d in report.days" :key="d.date">
                <td>{{ d.date }}</td>
                <td>{{ bytes(d.up) }}</td>
                <td>{{ bytes(d.down) }}</td>
                <td><b>{{ bytes(sum(d)) }}</b></td>
              </tr>
            </tbody>
          </table>
        </div>
        <p v-else class="empty-history">该 IP 在所选时间内没有流量记录</p>
      </template>
      <template v-else>
        <div class="caption"><h3>流量排行榜</h3><span>点选 IP 查看每日用量</span></div>
        <div class="rank-list" v-if="report.items.length">
          <button v-for="(item, i) in report.items" :key="item.address"
            class="rank-item" type="button" @click="inspect(item.address)">
            <span class="rank" :class="{ podium: !page && i < 3 }">{{ page * report.pageSize + i + 1 }}</span>
            <span class="rank-body">
              <span class="headline"><strong>{{ item.address }}</strong><b>{{ bytes(sum(item)) }}</b></span>
              <span class="bar"><span :style="{ width: share(item, report.total) + '%' }"></span></span>
              <span class="breakdown">
                <span>上传 {{ bytes(item.up) }}</span><span>下载 {{ bytes(item.down) }}</span>
                <span>{{ share(item, report.total).toFixed(1) }}%</span>
              </span>
            </span>
            <ChevronRight />
          </button>
        </div>
        <p v-else class="empty-history">所选时间内暂无 IP 流量记录</p>
        <div class="pages" v-if="page || report.count > report.pageSize">
          <button type="button" class="link" :disabled="!page" @click="turn(-1)">上一页</button>
          <span>第 {{ page + 1 }} 页</span>
          <button type="button" class="link" :disabled="(page + 1) * report.pageSize >= report.count" @click="turn(1)">下一页</button>
        </div>
      </template>
      <p class="minor">统计始于北京时间 {{ report.since }}，保留最近 90 个自然日的记录，仅显示有流量的日期。同一公网 IP 下的设备合并计算。</p>
      <p v-if="report.sampled" class="minor">含升级期间的每秒采样，极短会话可能漏计。配额以全组用量为准。</p>
    </template>
  </section>
</template>

<style scoped>
/* 沿用管理弹窗的配色与间距，长 IPv6 地址在窄屏上折行。 */
.ip-history { font-variant-numeric: tabular-nums; min-width: 0; }
.ranges, .lookup, .back, .period, .pages, .caption, .headline, .breakdown {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.ranges { margin: 12px 0; flex-wrap: wrap; }
.ranges button { font-size: 13px; min-height: 34px; padding: 5px 6px; flex: 1 0 auto; }
input { height: 38px; font-size: 14px; padding: 0 10px; }
input[type="date"] { margin-bottom: 10px; }
.lookup { position: relative; }
.lookup input { padding-right: 38px; }
.lookup .icon { position: absolute; right: 4px; color: var(--green); }
.ip-history button:disabled { cursor: default; }
.back { flex-wrap: wrap; overflow-wrap: anywhere; }
.back strong { font-size: 14px; }
.period, .caption, .pages { font-size: 12px; color: var(--muted); margin-top: 10px; }
.period .link { font-size: 13px; gap: 4px; }
.period svg { width: 14px; }
.usage-box { margin-top: 6px; }
h3 { font-size: 15px; margin: 14px 0 0; }
.caption h3 { margin: 0; color: var(--green); }
.caption { margin-top: 16px; }
.rank-list { max-height: 36vh; overflow-y: auto; margin-top: 5px; }
.rank-item {
  width: 100%; padding: 12px 2px; text-align: left;
  border: none; border-radius: 0; gap: 9px;
}
.rank-item + .rank-item { border-top: 1px solid var(--line); }
.rank-item:focus-visible { outline-offset: -2px; }
.rank { color: var(--muted); background: var(--line); border-radius: 7px; min-width: 26px; text-align: center; font-size: 13px; padding: 3px; }
.podium { background: var(--tint); color: var(--green); }
.rank-body { flex: 1; min-width: 0; }
.headline strong { overflow-wrap: anywhere; }
.headline b { white-space: nowrap; }
.bar, .bar span { display: block; border-radius: 4px; height: 5px; }
.bar { margin: 7px 0; background: var(--line); }
.bar span { background: var(--green); min-width: 2px; }
.breakdown { flex-wrap: wrap; justify-content: flex-start; color: var(--muted); font-weight: 400; font-size: 12px; }
.breakdown span:last-child { margin-left: auto; }
.rank-item svg { color: var(--muted); width: 15px; }
.history-scroll td:not(:first-child), .history-scroll th:not(:first-child) { text-align: right; }
.ip-history .minor { margin-top: 8px; }
@media (max-width: 480px) {
  .ranges { gap: 3px; }
  .ranges button { font-size: 12px; padding: 4px; }
  .rank-item { gap: 5px; padding-inline: 0; }
  .headline { font-size: 13px; }
  .rank-item svg { display: none; }
  .history-scroll td, .history-scroll th { font-size: 12px; padding-inline: 3px; }
}
</style>
