<!-- 按真实时间对齐节点延迟和独立的出口耗时。缺测处断开，孤立样本保留圆点。 -->
<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { availability, labels, stamp, type HistoryReport, type Point } from "./health";

const props = defineProps<{ data: HistoryReport }>();
const hidden = ref<number[]>([]);
const cursor = ref<number | null>(null);
const list = computed(() => props.data.series ?? []);
const count = computed(() => Math.floor(props.data.to / props.data.step) - Math.floor(props.data.from / props.data.step) + 1);
const first = computed(() => Math.floor(props.data.from / props.data.step) * props.data.step);
// 当前时间格可能尚未采样，默认选中有记录的最后一格。
const active = computed(() => {
  const latest = Math.max(first.value, ...list.value.map(s => s.points?.at(-1)?.at ?? 0));
  return Math.min(cursor.value ?? ((latest - first.value) / props.data.step), count.value - 1);
});
const visible = computed(() => list.value.filter(s => !hidden.value.includes(s.port)));
const ceiling = computed(() => {
  const top = Math.max(0, ...visible.value.flatMap(s => (s.points ?? []).map(v => v.rttMs ?? 0)));
  return Math.max(20, Math.ceil(top * 1.12 / (top > 100 ? 100 : 20)) * (top > 100 ? 100 : 20));
});
const colors: Record<number, string> = {9443: "var(--green)", 8389: "var(--blue)", 0: "var(--gold)"};
const y = [1, .75, .5, .25, 0];
const x = [0, .25, .5, .75, 1];

// 以分桶起点为横坐标，首个不完整区间贴齐左边界。
function pos(at: number) {
  return 100 * Math.max(0, at - props.data.from) / (props.data.to - props.data.from);
}
// 横轴按跨度显示本地时间，跨天时改用日期。
function tick(fraction: number) {
  const sec = props.data.from + (props.data.to - props.data.from) * fraction;
  const t = new Date(sec * 1000);
  return props.data.step >= 1800 ? (t.getMonth()+1) + "/" + t.getDate() : stamp(sec, false).slice(0,5);
}
// 同一条折线只连接相邻有值的时间格。短时间故障在横轴上另行标记。
const curves = computed(() => visible.value.map(s => {
  const points = s.points ?? [];
  const segments: string[] = [];
  const dots: Array<{x: number; y: number}> = [];
  let previous = -Infinity;
  for (const p of points) {
    if (p.rttMs === null) continue;
    const px = pos(p.at);
    const py = 100 - p.rttMs * 100 / ceiling.value;
    const contiguous = previous + props.data.step === p.at;
    segments.push((contiguous ? "L" : "M") + (px*10) + " " + (py*1.6));
    if (!contiguous) dots.push({x:px, y:py});
    previous = p.at;
  }
  return {
    port:s.port, path:segments.join(" "), dots,
    marks:points.filter(p => p.failed || p.warnings || p.unknown),
    values:new Map(points.map(p => [p.at,p])),
  };
}));
const at = computed(() => first.value + active.value * props.data.step);
const focused = computed(() => curves.value.map(c => ({port:c.port, point:c.values.get(at.value)})));
const hasData = computed(() => curves.value.some(c => c.path.length));
const stepLabel = computed(() => props.data.step < 60 ? "30 秒" : props.data.step < 3600 ? props.data.step / 60 + " 分钟" : "2 小时");

// 允许对照或单看一条线路，至少保留一个序列。
function toggle(port: number) {
  if (hidden.value.includes(port)) hidden.value = hidden.value.filter(v => v !== port);
  else if (visible.value.length > 1) hidden.value.push(port);
}
// 用指针、触摸或键盘选取时间格。
function inspect(e: PointerEvent) {
  const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
  const offset = Math.max(0,Math.min(1,(e.clientX - rect.left) / rect.width));
  const sec = props.data.from + offset * (props.data.to - props.data.from);
  cursor.value = Math.min(count.value - 1,Math.round((sec - first.value) / props.data.step));
}
// 单次查看只移动一格，避免越界。
function move(delta: number) {
  cursor.value = Math.max(0, Math.min(count.value-1, active.value + delta));
}
// 切换时间跨度后重新定位到最近的采样。
watch(() => props.data.step, () => {cursor.value = null});
// 区别无观测、无客户端和失效样本，提示含峰值和检查次数。
function value(p?: Point) {
  if (!p) return "无记录";
  if (p.rttMs === null) return p.failed ? "检查失败" : p.unknown ? "采集异常" : p.checks ? "无延迟样本" : "待机";
  return p.rttMs + " ms";
}
</script>

<template>
  <div class="trend">
    <div class="keys">
      <button type="button" v-for="s in list" :key="s.port" @click="toggle(s.port)"
        :aria-pressed="!hidden.includes(s.port)" :style="{'--color':colors[s.port]}">
        <i />{{ labels[s.port] }} <b>{{ availability(s) }}</b>
        <span>{{ s.checks - s.failed }}/{{ s.checks }} 次成功</span>
      </button>
    </div>
    <div class="scale"><span>延迟 (ms)</span><span>每 {{ stepLabel }} 汇总 · 本地时间</span></div>
    <div class="plot" tabindex="0" role="slider" aria-label="查看所选时间的延迟"
      :aria-valuemin="0" :aria-valuemax="count-1" :aria-valuenow="active"
      :aria-valuetext="stamp(at) + ' ' + focused.map(p=>labels[p.port]+' '+value(p.point)).join(' ')"
      @pointermove="inspect" @pointerdown="inspect" @pointerleave="cursor=null"
      @keydown.left.prevent="move(-1)" @keydown.right.prevent="move(1)"
      @keydown.home.prevent="cursor=0" @keydown.end.prevent="cursor=count-1">
      <div v-for="v in y" :key="v" class="grid" :style="{bottom: v*100+'%'}"><span>{{ ceiling*v }}</span></div>
      <svg viewBox="0 0 1000 160" preserveAspectRatio="none" aria-hidden="true">
        <path v-for="c in curves" :key="c.port" :d="c.path" :stroke="colors[c.port]"
          :stroke-dasharray="c.port === 0 ? '5 5' : undefined" fill="none" vector-effect="non-scaling-stroke" stroke-width="2"/>
      </svg>
      <div class="cross" :style="{left:pos(at)+'%'}"></div>
      <template v-for="c in curves" :key="c.port">
        <i class="dot" v-for="d in c.dots" :key="d.x" :style="{left:d.x+'%',top:d.y+'%',background:colors[c.port]}"/>
        <i class="mark" v-for="p in c.marks" :key="p.at" :class="{failure:p.failed}" :style="{left:pos(p.at)+'%'}"/>
      </template>
      <template v-for="v in focused" :key="v.port">
        <i v-if="v.point?.rttMs != null" class="dot focus" :style="{left:pos(at)+'%',bottom:v.point.rttMs*100/ceiling+'%',background:colors[v.port]}"/>
      </template>
      <span v-if="!hasData" class="no-data">所选时段暂无延迟样本</span>
    </div>
    <div class="times"><span v-for="v in x" :key="v">{{ tick(v) }}</span></div>
    <div class="readout">
      <time>{{ stamp(Math.max(at,data.from)) }}</time>
      <span v-for="v in focused" :key="v.port">
        <i :style="{background:colors[v.port]}"/>{{ labels[v.port] }} <b>{{ value(v.point) }}</b>
        <small v-if="v.point?.peakMs != null && v.point.peakMs.toFixed(1) !== v.point.rttMs?.toFixed(1)">峰值 {{ v.point.peakMs.toFixed(1) }} ms</small>
        <small v-if="v.point?.failed" class="bad">{{ v.point.failed }} 次失败</small>
        <small v-if="v.point?.warnings" class="warn">{{ v.point.warnings }} 次提醒</small>
        <small v-if="v.point?.unknown" class="warn">{{ v.point.unknown }} 次缺测</small>
      </span>
    </div>
    <p>点击图例筛选，移动指针或按方向键查看详情。实线为外部 TCP 连接延迟，虚线为服务器出口 HTTPS 耗时。空白表示没有样本，红色短线表示检测失败，橙色表示提醒或采集异常。</p>
  </div>
</template>

<style scoped>
/* 数字坐标用固定字号排版，图形按容器宽度缩放，窄屏保留可点选图例。 */
.keys, .keys button, .scale, .times, .readout, .readout span { display:flex; align-items:center; gap:8px; flex-wrap:wrap; }
.keys button { font-size:13px; padding:7px 11px; min-height:34px; font-weight:500; gap:6px; }
.keys button[aria-pressed=true] { border-color:color-mix(in srgb,var(--color) 42%,var(--line)); }
.keys button[aria-pressed=false] { opacity:.55; text-decoration:line-through; }
i { display:inline-block; width:8px; height:8px; border-radius:50%; background:var(--color); }
.scale,.times,.keys button span,.readout time,p { color:var(--muted); font-size:12px; }
.scale,.times { justify-content:space-between; }
.scale { margin:16px 0; }
.plot { height:160px; position:relative; margin:0 8px 0 44px; cursor:crosshair; touch-action:pan-y; }
.plot > * { pointer-events:none; position:absolute; }
.grid { width:100%; border-bottom:1px dashed var(--line); }
.grid span { position:absolute; right:calc(100% + 9px); transform:translateY(-50%); font-size:11px; color:var(--muted); }
svg { inset:0; width:100%; height:100%; overflow:visible; }
.cross { height:100%; border-left:1px solid var(--muted); opacity:.55; }
.dot { transform:translate(-50%,-50%); width:5px; height:5px; }
.focus { transform:translate(-50%,50%); width:10px; height:10px; border:2px solid var(--card); }
.mark { bottom:0; width:3px; border-radius:0; transform:translateX(-50%); background:var(--gold); }
.failure { background:var(--red); }
.times { margin:8px 0 12px 30px; font-size:11px; }
.readout { border-radius:9px; background:var(--soft); padding:10px 12px; gap:6px 20px; font-size:13px; }
.readout span { gap:5px; }
p { margin-top:10px; }
.no-data { inset:0; margin:auto; background:var(--card); height:fit-content; width:fit-content; color:var(--muted); font-size:13px; }
.bad {color:var(--red)} .warn {color:var(--gold)}
@media(max-width:580px){
  .keys button { font-size:12px; padding:6px 8px; }
  .keys button span { display:block; width:100%; font-size:11px; }
  .keys { display:grid; grid-template-columns:repeat(3,minmax(0,1fr)); gap:5px; }
  .keys button { display:block; padding:6px 2px; }
  .keys i { margin-right:3px; }
  .keys b { display:block; }
  .readout { display:grid; gap:4px; }
  .plot { height:134px; margin-left:36px; }
  .times { margin-left:23px; }
  .times span:nth-child(even) { display:none; }
}
</style>
