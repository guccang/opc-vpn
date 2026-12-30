<!-- 访客只看到领取流程，管理员可以分别管理邀请和长期授权。 -->
<script setup lang="ts">
import {
  clients,
  detect,
  directHint,
  fileType,
  guide,
  linkGuide,
} from "./clients";
import PlanFields from "./PlanFields.vue";
import PlanManager from "./PlanManager.vue";
import {
  draft,
  defaultSlots,
  slotText,
  at,
  bytes,
  states,
  remaining,
  percent,
  describe,
  type Usage,
} from "./plans";
import ClientPicker from "./ClientPicker.vue";
import NodeCards from "./NodeCards.vue";
import NodeStatus from "./NodeStatus.vue";
import { ref, reactive, computed, onMounted } from "vue";
import {
  Network,
  CirclePause,
  CalendarClock,
  Users,
  Plus,
  Copy,
  X,
  LogOut,
  Clock3,
  Link2,
  RefreshCw,
  Search,
  History,
  Download,
  Send,
  ShieldCheck,
  ArrowRight,
  ArrowUpRight,
  QrCode,
  Smartphone,
  LockKeyhole,
  Eye,
  EyeOff,
  Inbox,
} from "@lucide/vue";

const visitor = location.pathname === "/s/";
const downloaded = ref(false);
const scan = ref(false);
// 在同一个标签页内打开另一条分享时重新检查令牌。
if (visitor) window.addEventListener("hashchange", () => location.reload());
let token = location.hash.slice(1);
const format = ref("android");
const cards = ref<any[]>([]);
const current = computed(() => result.value.formats?.[format.value]);
const title = computed(() => clients[format.value]?.split(" · ")[1] || "通用");
const modes: Record<string, string> = {
  both: "双节点",
  reality: "Reality",
  ss: "SS2022",
};
const page = ref(visitor ? "loading" : "login"),
  tab = ref("授权管理"),
  password = ref(""),
  visible = ref(false),
  busy = ref(false),
  error = ref(""),
  toast = ref("");
const guests = ref<any[]>([]),
  events = ref<any[]>([]),
  search = ref(""),
  modal = ref(""),
  target = ref<any>(null),
  result = ref<any>({}),
  info = ref<any>({}),
  client = ref(""),
  code = ref("");
// 代理进程停止时仍允许已登录管理员查看独立的节点监控。
const runtimeDown = ref(false);
const usage = ref<Usage>({ total: { up: 0, down: 0 }, days: [] });
// 创建时使用服务端下发的新组默认值，打开旧组时使用它自己的并发上限。
const defaultConnectionLimit = ref(0);
const maxConnectionLimit = ref(0);
const form = reactive({
  shared: false,
  connectionLimit: 0,
  slots: defaultSlots(),
  policy: draft(),
  name: "",
  minutes: 10,
  quota: 1,
  platform: "auto",
  mode: "both",
  code: "",
});
// 复制、扫码与下载均指向当前选择的格式。
const shareURL = computed(() =>
  scan.value ? current.value.url : result.value.url,
);
const shareQR = computed(() =>
  scan.value ? current.value.qr : result.value.webQR,
);
const shareText = computed(() => {
  const until = new Date(result.value.expires * 1000).toLocaleString("zh-CN", {
    timeZoneName: "short",
    hour12: false,
  });
  const how = scan.value
    ? linkGuide[format.value] +
      "。请在到期前完成首次导入，临时链接过期后无法再次拉取。"
    : "请在浏览器中打开，" +
      (form.code ? "输入另行发送的提取码，" : "") +
      "确认兑换后将订阅地址导入客户端。请勿直接导入此网页链接。";
  return (
    "NodeHub · " +
    (scan.value ? clients[format.value] : "网页领取") +
    "\n" +
    how +
    "\n使用授权 · " +
    describe(form.policy) +
    (form.shared
      ? `\n全组共享流量和期限，${slotText(result.value)}。满额请稍后重试。`
      : "") +
    "\n邀请有效期至 " +
    until +
    "\n" +
    shareURL.value
  );
});
// 普通和共享邀请都优先展示客户端导入码。设置提取码时服务端只提供网页入口。
function showInvite(data: any) {
  result.value = data;
  format.value = form.platform === "auto" ? "android" : form.platform;
  scan.value = Boolean(data.formats?.[format.value]);
  cards.value = [];
  downloaded.value = false;
  modal.value = "result";
}
let offset = 0,
  toastTimer: any;
const now = ref(Date.now() / 1000);
setInterval(() => {
  now.value = Date.now() / 1000 + offset;
}, 1000);
// 同一页面内用服务器时间修正手机时钟偏差。
async function api(path: string, data: any = {}) {
  const r = await fetch("/api/" + path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(data),
  });
  const j = await r.json();
  if (r.status === 401 && !visitor) {
    page.value = "login";
    modal.value = "";
    result.value = {};
  }
  if (!r.ok) throw Object.assign(Error(j.error || "操作未完成"), { status: r.status });
  if (j.now) {
    offset = j.now - Date.now() / 1000;
    now.value = j.now;
  }
  return j;
}
// 将失败信息留在正在操作的窗口中。
async function run(fn: () => Promise<void>) {
  if (busy.value) return;
  error.value = "";
  busy.value = true;
  try {
    await fn();
  } catch (e: any) {
    error.value = e.message || "无法连接服务";
  } finally {
    busy.value = false;
  }
}
// 管理员数据仅在通过身份校验后加载。
async function refresh() {
  let data;
  try {
    data = await api("list");
  } catch (e: any) {
    // 列表接口在校验会话后才报告代理不可用。其他错误继续走登录或原有提示流程。
    if (e.status !== 503) throw e;
    runtimeDown.value = true;
    page.value = "admin";
    return;
  }
  runtimeDown.value = false;
  defaultConnectionLimit.value = data.defaultConnectionLimit;
  maxConnectionLimit.value = data.maxConnectionLimit;
  guests.value = data.guests;
  events.value = data.events;
  page.value = "admin";
}
// 不在预览阶段自动兑换。
onMounted(async () => {
  if (visitor) {
    document.title = "NodeHub · 领取订阅";
    try {
      info.value = await api("info", { token });
      client.value =
        info.value.platform === "auto" ? detect() : info.value.platform;
      page.value = "claim";
    } catch (e: any) {
      page.value = "expired";
      error.value = e.message;
    }
  } else {
    try {
      await refresh();
    } catch {
      page.value = "login";
    }
  }
});
// 使用表单局部字段，关闭弹窗即丢弃输入，改密成功后重新加载登录页。
function changePassword(event: Event) {
  const fields = new FormData(event.currentTarget as HTMLFormElement);
  run(async () => {
    if (fields.get("newPassword") !== fields.get("confirmPassword"))
      throw Error("两次输入的新密码不一致");
    await api("password", Object.fromEntries(fields));
    location.replace("/admin?password-changed=1");
  });
}
// 一次性提示只保留操作结果，不记录密码。
const passwordChanged = !visitor && location.search === "?password-changed=1";
if (passwordChanged) history.replaceState(null, "", "/admin");
// 管理员登录后清空输入框。
function login() {
  run(async () => {
    await api("login", { password: password.value });
    password.value = "";
    await refresh();
  });
}
// 清空本机已显示的后台数据。
function logout() {
  run(async () => {
    await api("logout");
    location.replace("/");
  });
}
// 以分钟或小时显示分享链接的倒计时。
function left(ts: number) {
  const t = Math.ceil(ts - now.value);
  if (t <= 0) return "已过期";
  return (
    (t >= 3600 ? Math.floor(t / 3600) + " 小时 " : "") +
    String(Math.floor((t % 3600) / 60)).padStart(2, "0") +
    ":" +
    String(t % 60).padStart(2, "0")
  );
}
// 显示本机所在时区。
function date(ts: number) {
  return new Date(ts * 1000).toLocaleString("zh-CN", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}
// 区分分享入口与实际网络权限。
function status(g: any) {
  return g.revoked
    ? "已撤销"
    : g.quota > 0 && g.used >= g.quota
      ? "已领完"
      : g.expires <= now.value
        ? "已过期"
        : blocked(g)
          ? "受限"
          : "可兑换";
}
// 受限用户无法继续领取，分享本身的有效期仍保留。
function blocked(g: any) {
  return ["paused", "expired", "exhausted"].includes(g.plan.state);
}
const blockedCount = computed(() => guests.value.filter(blocked).length);
const active = computed(
  () => guests.value.filter((g) => g.plan.state === "active").length,
);
const openCount = computed(
  () => guests.value.filter((g) => status(g) === "可兑换").length,
);
const filtered = computed(() =>
  guests.value.filter((g) =>
    g.name.toLowerCase().includes(search.value.trim().toLowerCase()),
  ),
);
// 创建与重置使用相同的邀请限制。
function open(action: string, g: any = null) {
  target.value = g;
  error.value = "";
  result.value = {};
  modal.value = action;
  toast.value = "";
  Object.assign(form, {
    name: g?.name || "",
    shared: Boolean(g?.connectionLimit),
    slots: g?.plan?.slots ? { ...g.plan.slots } : defaultSlots(),
    connectionLimit: g?.connectionLimit || defaultConnectionLimit.value,
    policy: draft(g?.plan),
    minutes: 10,
    quota: 1,
    platform: g?.platform || "auto",
    mode: g?.mode || "both",
    code: "",
  });
}
// 在管理员停留列表时更新用量，避免覆盖正在编辑的草稿。
setInterval(() => {
  if (
    !document.hidden &&
    page.value === "admin" &&
    !modal.value &&
    tab.value === "授权管理" &&
    !busy.value
  )
    run(refresh);
}, 15000);
// 只拉取共享组的计数，不刷新管理草稿；读取失败时不把旧快照当成当前值。
let readingSlots = false;
setInterval(async () => {
  if (
    document.hidden ||
    page.value !== "admin" ||
    busy.value ||
    readingSlots ||
    (modal.value && modal.value !== "manage") ||
    tab.value !== "授权管理"
  )
    return;
  const groups = guests.value.filter(
    (g) => g.connectionLimit && g.plan.state === "active",
  );
  if (!groups.length) return;
  readingSlots = true;
  try {
    const current = await api("connections", { action: "summary" });
    for (const g of groups) g.occupancy = current[g.id] ?? null;
  } catch {
    for (const g of groups) g.occupancy = null;
  } finally {
    readingSlots = false;
  }
}, 3000);
// 首次打开以及变更后都获取最新历史和授权版本。
async function details(id: number) {
  await refresh();
  target.value = guests.value.find((g) => g.id === id);
  if (!target.value) throw Error("未找到访客");
  usage.value = await api("history", { id });
  modal.value = "manage";
}
// 单独加载管理窗口，无需获取访客的私人链接。
function manage(g: any) {
  toast.value = "";
  run(() => details(g.id));
}
// 管理请求带当前版本，防止与另一台设备的管理操作冲突。
function updatePlan(data: Record<string, unknown>) {
  run(async () => {
    const id = target.value.id;
    await api("manage", { ...data, id, revision: target.value.plan.revision });
    await details(id);
    notice("已更新授权 · " + states[target.value.plan.state]);
  });
}
// 关闭后不在普通管理列表回显私人链接。
function close() {
  if (!busy.value) {
    modal.value = "";
    error.value = "";
    result.value = {};
    cards.value = [];
    form.code = "";
  }
}
// 生成六位提取码，由分享人另行发送。
function makeCode() {
  form.code = String(
    crypto.getRandomValues(new Uint32Array(1))[0] % 1000000,
  ).padStart(6, "0");
}
// 变更授权后刷新列表，生成的明文分享地址只在此时显示。
function submit() {
  run(async () => {
    const action = modal.value;
    // 补发只传授权编号，实际剩余次数、到期时间和两种入口均由服务端返回。
    const data = await api(
      action,
      action === "scan"
        ? { id: target.value.id }
        : {
            ...form,
            slots: form.shared && action === "create" ? form.slots : undefined,
            quota: form.shared ? 0 : form.quota,
            connectionLimit:
              form.shared && action === "create" ? form.connectionLimit : undefined,
            id: target.value?.id,
          },
    );
    if (data.resent) form.quota = data.remaining;
    if (data.url) {
      showInvite(data);
    } else {
      modal.value = "";
      notice("已更新授权");
    }
    await refresh();
  });
}
// 在用户确认客户端后发起一次兑换。
function claim() {
  run(async () => {
    result.value = await api("redeem", {
      token,
      platform: client.value,
      code: code.value,
    });
    page.value = "done";
    history.replaceState(null, "", "/s/");
    token = "";
    code.value = "";
  });
}
// 剪贴板操作反馈。
function notice(s: string) {
  toast.value = s;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (toast.value = ""), 2400);
}
// 复制由用户显式触发，不写入远程剪贴板服务。
async function copy(s: string) {
  try {
    await navigator.clipboard.writeText(s);
    notice("已复制到剪贴板");
  } catch {
    notice("请长按链接手动复制");
  }
}
// 只有管理员明确点击才消耗一次邀请，标准节点码不会随邀请过期。
function revealNodes() {
  run(async () => {
    const r = await fetch(current.value.url + "?cards=1");
    const data = await r.json();
    if (!r.ok) throw Error(data.error || "节点领取失败");
    cards.value = data.nodes;
    await refresh();
  });
}
// 单次手动下载与客户端订阅刷新分开计数。
async function downloadFile(offline = false) {
  if (downloaded.value || busy.value) return;
  busy.value = true;
  try {
    const r = await fetch(
      offline
        ? current.value.url + "?offline=1"
        : result.value.url + "?download=1",
    );
    if (!r.ok) {
      notice("下载不可用，请检查个人订阅");
      return;
    }
    const a = document.createElement("a");
    a.href = URL.createObjectURL(await r.blob());
    a.download =
      "NodeHub." +
      fileType(offline ? format.value : client.value).toLowerCase();
    a.click();
    downloaded.value = true;
    if (offline) await refresh();
    setTimeout(() => URL.revokeObjectURL(a.href), 60000);
  } catch {
    notice("下载失败，请检查网络");
  } finally {
    busy.value = false;
  }
}
const labels: Record<string, string> = {
  create: "创建分享",
  replace: "重置授权",
  scan: "补发分享链接",
  disable: "停用用户",
  revoke: "撤销分享",
  result: "分享链接已生成",
};
</script>

<template>
  <div v-if="page !== 'admin'" class="gate">
    <section class="portal" :class="{ wide: !visitor }">
      <aside v-if="!visitor">
        <div class="brand"><Network />NodeHub</div>
        <div class="lead">
          <small>PRIVATE NETWORK</small>
          <h1>节点分发中心</h1>
          <p>创建临时邀请，管理每一份个人订阅。</p>
        </div>
        <svg class="map" viewBox="0 0 420 265" fill="none" aria-hidden="true">
          <g stroke="#72dfc8" opacity=".24">
            <circle
              v-for="r in [56, 91, 126, 161, 196, 231]"
              cx="207"
              cy="188"
              :r="r"
              :key="r"
            />
          </g>
          <path
            d="M-10 190Q84 9 207 155T431 84M58 266Q155 32 338 84"
            stroke="#67dfbf"
            stroke-width="1.8"
            stroke-dasharray="5 5"
          />
          <g
            v-for="p in [
              [69, 109],
              [207, 155],
              [338, 84],
              [310, 217],
              [102, 189],
            ]"
            :key="p[0]"
            :transform="'translate(' + p.join(' ') + ')'"
          >
            <circle r="16" fill="#60f0cb" opacity=".13" />
            <circle r="6" fill="#92ffde" />
          </g>
        </svg>
      </aside>
      <section class="paper">
        <div class="brand dark" v-if="visitor"><Network />NodeHub</div>
        <form v-if="page === 'login'" @submit.prevent="login">
          <div class="square"><LockKeyhole /></div>
          <h2>管理员登录</h2>
          <p v-if="passwordChanged" role="status">密码已修改，所有管理会话已退出。请用新密码登录。</p>
          <p v-else>使用独立的 NodeHub 管理密码。</p>
          <label>管理密码</label>
          <div class="field">
            <input
              required
              :type="visible ? 'text' : 'password'"
              v-model="password"
              autocomplete="current-password"
              placeholder="输入管理密码"
            /><button
              type="button"
              class="icon"
              aria-label="显示或隐藏密码"
              @click="visible = !visible"
            >
              <component :is="visible ? EyeOff : Eye" />
            </button>
          </div>
          <p class="err" v-if="error">{{ error }}</p>
          <button class="primary full" :disabled="busy">
            登录后台 <ArrowRight />
          </button>
        </form>
        <template v-if="page === 'loading'">正在检查分享链接…</template>
        <template v-if="page === 'expired'"
          ><div class="square"><Clock3 /></div>
          <h2>分享不可用</h2>
          <p>{{ error }}</p>
          <p>请向分享人索取新链接。</p></template
        >
        <form v-if="page === 'claim'" @submit.prevent="claim">
          <h2>{{ info.shared ? "领取共享订阅" : "领取个人订阅" }}</h2>
          <p>
            {{ modes[info.mode] }} ·
            {{
              info.shared
                ? "有效期内不限领取次数"
                : "还可兑换 " + info.remaining + " 次"
            }}
          </p>
          <p class="policy-note">{{ describe(info.policy) }}</p>
          <p v-if="info.shared" class="minor">
            全组共用期限和流量，{{ slotText(info) }}。领取不占名额，满额请稍后重试。
          </p>
          <div class="hint">
            <Clock3 />邀请剩余时间 <b>{{ left(info.expires) }}</b>
          </div>
          <template v-if="info.platform === 'auto'"
            ><label>设备与客户端</label><ClientPicker v-model="client"
          /></template>
          <div class="fixed-client" v-else>
            <Smartphone />{{ clients[client] }}
          </div>
          <template v-if="info.protected"
            ><label>六位提取码</label
            ><input
              v-model="code"
              inputmode="numeric"
              required
              pattern="[0-9]{6}"
              maxlength="6"
          /></template>
          <p class="err" v-if="error">{{ error }}</p>
          <button class="primary full" :disabled="busy || info.expires <= now">
            {{ busy ? "正在准备…" : "确认兑换" }} <ArrowRight />
          </button>
          <p class="minor">
            {{
              info.shared ? "" : "确认后消耗一次兑换机会。"
            }}请保存订阅地址，后续更新无需再次兑换。
          </p>
        </form>
        <template v-if="page === 'done'">
          <h2>订阅已就绪</h2>
          <p>
            {{ clients[client] }} ·
            {{
              result.shared
                ? `全组共享，${slotText(result)}`
                : "仅供本人使用"
            }}
          </p>
          <p class="policy-note">{{ describe(result.policy) }}</p>
          <div class="qr share-qr" v-if="!result.nodes">
            <img :src="result.qr" alt="个人订阅二维码" />
          </div>
          <NodeCards v-else :nodes="result.nodes" @copy="copy" />
          <label v-if="result.nodes">个人订阅</label>
          <div class="field">
            <input
              readonly
              :value="result.url"
              @focus="($event.target as HTMLInputElement).select()"
            /><button
              class="icon"
              @click="copy(result.url)"
              aria-label="复制地址"
            >
              <Copy />
            </button>
          </div>
          <button class="primary full" @click="copy(result.url)">
            <Copy />复制个人订阅地址
          </button>
          <a class="btn full" v-if="result.install" :href="result.install"
            >尝试一键导入 <ArrowUpRight
          /></a>
          <button
            class="btn full"
            :disabled="busy || downloaded"
            @click="downloadFile()"
          >
            <Download />{{
              downloaded
                ? "已下载配置"
                : fileType(client) === "TXT"
                  ? "下载节点链接 TXT（一次）"
                  : "下载 YAML 配置（一次）"
            }}
          </button>
          <p class="minor">
            {{
              client === "android"
                ? "Clash Meta → 配置 → ＋ → 从 URL 导入。"
                : guide[client] + "。"
            }}请在离开前保存订阅地址。邀请过期后仍可在授权有效期内使用。到期、超额或暂停后请联系分享人。
          </p>
        </template>
      </section>
    </section>
  </div>
  <template v-else>
    <header>
      <div class="wrap top">
        <div class="brand dark"><Network />NodeHub</div>
        <span class="divider"></span><span class="muted">管理控制台</span
        >
        <button class="ghost" @click="open('password')"><LockKeyhole />修改密码</button>
        <button class="ghost" @click="logout"><LogOut />退出</button>
      </div>
    </header>
    <main class="wrap">
      <section class="heading">
        <div>
          <h1>节点分发</h1>
          <p>查看节点状态，管理临时邀请、授权期限与流量配额。</p>
        </div>
        <button v-if="!runtimeDown" class="primary" @click="open('create')">
          <Plus />创建分享
        </button>
      </section>
      <NodeStatus :request="api" :paused="!!modal" />
      <div v-if="runtimeDown" class="panel runtime-down" role="status">
        <p>暂时无法同步代理授权，仍可查看节点监控。<button class="link" @click="run(refresh)">重新连接</button></p>
      </div>
      <template v-else>
      <section class="metrics">
        <div
          v-for="(m, i) in [
            { n: '访客总数', v: guests.length, icon: Users },
            { n: '可兑换链接', v: openCount, icon: Link2 },
            { n: '使用中', v: active, icon: ShieldCheck },
            { n: '受限访客', v: blockedCount, icon: CirclePause },
          ]"
          :key="i"
        >
          <span class="square"><component :is="m.icon" /></span>
          <div>
            {{ m.n }}<strong>{{ m.v }}</strong>
          </div>
        </div>
      </section>
      <div class="panel">
        <div class="toolbar">
          <nav>
            <button
              v-for="t in ['授权管理', '操作记录']"
              :class="{ selected: tab === t }"
              @click="tab = t"
              :key="t"
            >
              <component :is="t === '授权管理' ? Users : History" />{{ t }}
            </button>
          </nav>
          <div class="find" v-if="tab === '授权管理'">
            <Search /><input v-model="search" placeholder="搜索访客备注" />
          </div>
          <button class="icon" aria-label="刷新列表" @click="run(refresh)">
            <RefreshCw />
          </button>
        </div>
        <p v-if="error && !modal" class="err">{{ error }}</p>
        <template v-if="tab === '授权管理'">
          <div v-if="!filtered.length" class="empty">
            <div class="square"><Send /></div>
            <h3>{{ search ? "没有匹配的访客" : "创建第一份分享" }}</h3>
            <p>
              {{
                search
                  ? "换一个关键词试试。"
                  : "对方打开链接并确认兑换后，即可获得独立的个人订阅。"
              }}
            </p>
            <button v-if="!search" class="btn" @click="open('create')">
              <Plus />创建分享
            </button>
          </div>
          <div v-else class="scroll guest-scroll">
            <table class="guest-table">
              <thead>
                <tr>
                  <th>访客 / 客户端</th>
                  <th>授权状态</th>
                  <th>本期流量</th>
                  <th>使用期限</th>
                  <th>邀请 / 已兑换</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="g in filtered" :key="g.id">
                  <td class="who">
                    <strong>{{ g.name }}</strong><small
                      >{{ clients[g.platform] }} · {{ modes[g.mode] }}</small
                    >
                  </td>
                  <td class="state-cell">
                    <span
                      class="badge"
                      :class="{
                        good: g.plan.state === 'active',
                        stop: blocked(g),
                      }"
                      >{{ states[g.plan.state] }}</span
                    >
                    <small
                      v-if="g.connectionLimit"
                      class="shared-live"
                      :class="{ filled: g.plan.slots.mode === 'ip'
                        ? g.occupancy?.held >= g.plan.slots.maxIPs
                        : g.occupancy?.connections >= g.connectionLimit }"
                    >
                      <template v-if="g.plan.slots.mode === 'ip'">
                        IP 名额 {{ g.occupancy?.held ?? "—" }} / {{ g.plan.slots.maxIPs }}
                        <br />{{ g.occupancy?.online ?? "—" }} 在线 · {{ g.occupancy?.connections ?? "—" }} 条连接
                      </template>
                      <template v-else>共享 {{ g.occupancy?.connections ?? "—" }} / {{ g.connectionLimit }} 条{{ g.occupancy?.connections >= g.connectionLimit ? " · 已满" : "" }}</template>
                    </small>
                    <small
                      v-if="g.plan.state === 'active' && percent(g.plan) >= 90"
                      class="low-text"
                      >即将用尽</small
                    >
                  </td>
                  <td class="traffic-cell" data-label="本期流量">
                    <div>
                      {{ bytes(g.plan.up + g.plan.down) }}
                      <span class="muted"
                        >/ {{ g.plan.cap ? bytes(g.plan.cap) : "不限" }}</span
                      >
                      <progress
                        v-if="g.plan.cap"
                        :value="percent(g.plan)"
                        max="100"
                        :class="{ low: percent(g.plan) >= 90 }"
                        aria-label="已用比例"
                      ></progress>
                      <small v-else>{{
                        g.plan.nextReset
                          ? date(g.plan.nextReset) + " 重置"
                          : "上传 + 下载"
                      }}</small>
                    </div>
                  </td>
                  <td class="time-cell" data-label="使用期限">
                    <div>
                      {{ remaining(g.plan, now)
                      }}<small v-if="g.plan.starts > now"
                        >{{ at(g.plan.starts) }} 生效</small
                      ><small v-else-if="g.plan.until">{{
                        at(g.plan.until)
                      }}</small>
                    </div>
                  </td>
                  <td class="invite-cell" data-label="邀请 / 已兑换">
                    <div>
                      {{ status(g) }} ·
                      {{
                        g.connectionLimit
                          ? "已领 " + g.used + " 次"
                          : g.used + " / " + g.quota
                      }}<small>{{ date(g.expires) }} 到期</small>
                    </div>
                  </td>
                  <td class="guest-actions">
                    <button
                      class="manage-open"
                      :disabled="busy"
                      @click="manage(g)"
                    >
                      {{ g.disabled ? "查看记录" : "管理" }}
                    </button>
                    <button
                      v-if="g.canScan && status(g) === '可兑换'"
                      class="link"
                      :disabled="busy"
                      @click="open('scan', g)"
                      title="补发网页领取链接和客户端导入码"
                    >
                      补发链接
                    </button>
                    <button
                      v-if="
                        !g.disabled &&
                        !g.revoked &&
                        g.expires > now &&
                        (g.connectionLimit || g.used < g.quota)
                      "
                      class="link"
                      @click="open('revoke', g)"
                    >
                      撤销分享
                    </button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>
        <template v-else>
          <div v-if="!events.length" class="empty">
            <Inbox />
            <p>还没有操作记录</p>
          </div>
          <div v-else class="scroll">
            <table>
              <thead>
                <tr>
                  <th>时间</th>
                  <th>访客</th>
                  <th>操作</th>
                  <th>客户端</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="(e, i) in events" :key="i">
                  <td>{{ date(e.at) }}</td>
                  <td>{{ e.name }}</td>
                  <td>{{ e.kind }}</td>
                  <td>{{ clients[e.client] || "—" }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>
      </div>
      <footer>
        <ShieldCheck />{{
          tab === "授权管理"
            ? "共享连接数每 3 秒刷新，用量每 15 秒刷新。邀请到期只关闭领取入口。"
            : "显示最近 200 条记录，时间按本机时区显示。"
        }}
      </footer>
      </template>
    </main>
    <div v-if="modal" class="shade" :key="modal">
      <form v-if="modal === 'password'" class="dialog" role="dialog" aria-modal="true"
        aria-label="修改管理员密码" @submit.prevent="changePassword" @keydown.esc="close">
        <div class="row title">
          <h2>修改管理员密码</h2>
          <button type="button" class="icon" @click="close" aria-label="关闭"><X /></button>
        </div>
        <p>保存后，所有管理员都需要重新登录。已连接的设备可继续使用。</p>
        <label for="old-pass">当前密码</label>
        <input id="old-pass" name="password" type="password" autocomplete="current-password" required autofocus />
        <label for="new-pass">新密码</label>
        <input id="new-pass" name="newPassword" type="password" autocomplete="new-password" required
          placeholder="15 至 128 个字符，首尾不能有空白" />
        <label for="confirm-pass">确认新密码</label>
        <input id="confirm-pass" name="confirmPassword" type="password" autocomplete="new-password" required />
        <p v-if="error" role="alert" class="err">{{ error }}</p>
        <div class="actions">
          <button type="button" @click="close" :disabled="busy">取消</button>
          <button class="primary" :disabled="busy">{{ busy ? "保存中…" : "保存并重新登录" }}</button>
        </div>
      </form>
      <PlanManager
        v-else-if="modal === 'manage'"
        :key="target.plan.revision"
        :id="target.id"
        :platform="target.platform"
        :request="api"
        @copy="copy"
        :name="target.name"
        :plan="target.plan"
        :occupancy="target.occupancy"
        :limit="target.connectionLimit"
        :max-limit="maxConnectionLimit"
        :usage="usage"
        :busy="busy"
        :error="error"
        :now="now"
        @close="close"
        @other="open($event, target)"
        @send="updatePlan"
        @reset-error="error = ''"
      />
      <form
        v-else
        class="dialog"
        :class="{
          'client-dialog': modal === 'create' || modal === 'result',
          'create-dialog': modal === 'create',
        }"
        @submit.prevent="submit"
        role="dialog"
        aria-modal="true"
      >
        <div class="row title">
          <h2>{{ labels[modal] }}</h2>
          <button class="icon" type="button" @click="close" aria-label="关闭">
            <X />
          </button>
        </div>
        <template v-if="modal === 'result' && cards.length">
          <h3>{{ form.name }} · 独立节点码</h3>
          <NodeCards :nodes="cards" @copy="copy" />
          <button type="button" class="btn full" @click="close">完成</button>
        </template>
        <template v-else-if="modal === 'result'">
          <p>
            {{ form.shared ? "共享组" : "发给" }} {{ form.name }} · 剩余
            {{ left(result.expires) }} ·
            {{
              form.shared
                ? `不限次领取 · ${slotText(result)}`
                : form.quota + " 次兑换"
            }}
          </p>
          <p class="policy-note">{{ describe(form.policy) }}</p>
          <div v-if="current && result.webQR" class="segments share-tabs">
            <button
              type="button"
              :class="{ chosen: scan }"
              :aria-pressed="scan"
              @click="scan = true"
            >
              <Smartphone />直接导入
            </button>
            <button
              type="button"
              :class="{ chosen: !scan }"
              :aria-pressed="!scan"
              @click="scan = false"
            >
              网页领取
            </button>
          </div>
          <div v-if="scan && form.platform === 'auto'" class="format-select">
            <label for="format">客户端</label>
            <select id="format" v-model="format" :disabled="busy">
              <option
                v-for="id in Object.keys(clients).filter(
                  (k) => result.formats[k],
                )"
                :key="id"
                :value="id"
              >
                {{ clients[id] }}
              </option>
            </select>
          </div>
          <div
            v-if="
              result.expires <= now ||
              (downloaded && !form.shared && form.quota === 1)
            "
            class="warning"
          >
            {{
              downloaded ? "已下载离线配置，兑换次数已用完。" : "邀请已过期。"
            }}
          </div>
          <template v-else>
            <div v-if="!scan" class="scan-guide warning">
              <strong>仅用相机或浏览器扫码，勿用 Clash 扫此码</strong>
              <p>
                打开网页后，{{ form.code ? "输入提取码，" : "" }}确认兑换，再将订阅地址导入客户端。
              </p>
            </div>
            <div class="qr share-qr">
              <img
                :src="shareQR"
                :alt="scan ? clients[format] + ' 导入码' : '网页领取二维码'"
              />
            </div>
            <div class="scan-guide" v-if="scan">
              <strong>{{ guide[format] }}</strong>
              <p>{{ directHint(format) }}</p>
            </div>
            <div class="field">
              <input
                readonly
                :value="shareURL"
                @focus="($event.target as HTMLInputElement).select()"
              /><button
                type="button"
                class="icon"
                @click="copy(shareURL)"
                :aria-label="scan ? '复制客户端导入地址' : '复制浏览器领取地址'"
              >
                <Copy />
              </button>
            </div>
            <div v-if="form.code" class="hint">
              另行发送提取码 <b>{{ form.code }}</b><button
                type="button"
                class="icon"
                @click="copy(form.code)"
              >
                <Copy />
              </button>
            </div>
            <div class="actions">
              <a
                :href="shareQR"
                :download="
                  scan ? 'NodeHub-' + format + '.png' : 'NodeHub-Web.png'
                "
                class="btn"
                ><QrCode />{{ scan ? "保存导入码" : "保存网页码" }}</a
              ><button type="button" class="primary" @click="copy(shareURL)">
                <Copy />{{ scan ? "复制导入链接" : "复制网页链接" }}
              </button>
            </div>
            <div class="actions quick-actions">
              <a
                class="btn"
                v-if="scan && current.install"
                :href="current.install"
                >一键导入 {{ title }}<ArrowUpRight
              /></a>
              <button type="button" class="btn" @click="copy(shareText)">
                复制分享文案
              </button>
            </div>
            <button
              v-if="scan && format === 'generic'"
              class="btn full"
              type="button"
              :disabled="busy || downloaded"
              @click="revealNodes"
            >
              生成长期节点码{{ form.shared ? "" : "（消耗 1 次兑换）" }}
            </button>
            <button
              v-if="scan"
              class="link full"
              type="button"
              :disabled="busy || downloaded"
              @click="downloadFile(true)"
            >
              <Download />{{
                downloaded
                  ? "离线配置已下载"
                  : "下载离线 " +
                    fileType(format) +
                    (form.shared ? "" : "（消耗 1 次兑换）")
              }}
            </button>
            <p class="minor">
              {{
                result.resent
                  ? "网页和导入码沿用原邀请的领取规则。再次补发会替换这两个入口。"
                  : form.shared
                    ? "全组共享使用期限和流量。满额时，新用户需等待名额释放。"
                    : result.directURL
                      ? "直扫和网页共用兑换次数。"
                      : ""
              }}临时邀请请在关闭前保存。领取后，可在「管理 → 查看订阅」复制长期订阅。
            </p>
          </template>
        </template>
        <template v-else>
          <template v-if="modal === 'create' || modal === 'replace'">
            <div :class="{ 'create-layout': modal === 'create' }">
              <div>
                <template v-if="modal === 'create'">
                  <label>授权方式</label>
                  <div class="segments share-kind">
                    <button
                      type="button"
                      :class="{ chosen: !form.shared }"
                      :aria-pressed="!form.shared"
                      @click="form.shared = false"
                    >
                      普通授权
                    </button>
                    <button
                      type="button"
                      :class="{ chosen: form.shared }"
                      :aria-pressed="form.shared"
                      @click="form.shared = true"
                    >
                      <Users />共享授权
                    </button>
                  </div>
                  <label>{{
                    form.shared ? "共享组备注" : "访客备注"
                  }}</label><input
                    required
                    v-model.trim="form.name"
                    maxlength="48"
                    :placeholder="
                      form.shared ? '例如，玩家共享组' : '例如，家人的手机'
                    "
                    autofocus
                  />
                  <label>设备与客户端</label>
                  <ClientPicker v-model="form.platform" auto />
                  <label>分配线路</label>
                  <div class="segments">
                    <button
                      type="button"
                      v-for="(n, m) in modes"
                      :class="{ chosen: form.mode === m }"
                      @click="form.mode = m"
                      :key="m"
                    >
                      {{ n }}
                    </button>
                  </div>
                </template>
                <p v-else class="warning">
                  重置「{{
                    target.name
                  }}」将立即注销旧邀请、订阅和节点凭据，并生成新邀请。原使用期限和已用流量保留。
                </p>
                <div class="pair">
                  <div>
                    <label>邀请有效期（分钟）</label
                    ><input
                      type="number"
                      min="1"
                      max="10080"
                      required
                      v-model.number="form.minutes"
                    />
                  </div>
                  <div v-if="form.shared">
                    <label>可兑换次数</label>
                    <div class="no-quota">有效期内不限次</div>
                  </div>
                  <div v-else>
                    <label>可兑换次数</label
                    ><input
                      type="number"
                      min="1"
                      max="10"
                      required
                      v-model.number="form.quota"
                    />
                  </div>
                </div>
                <div class="presets">
                  <button
                    type="button"
                    v-for="(v, k) of {
                      '10 分钟': 10,
                      '1 小时': 60,
                      '24 小时': 1440,
                    }"
                    @click="form.minutes = v"
                    :key="k"
                  >
                    {{ k }}
                  </button>
                </div>
              </div>
              <div>
                <section v-if="modal === 'create'" class="new-plan">
                  <h3><CalendarClock />使用授权</h3>
                  <PlanFields
                    v-model="form.policy"
                    v-model:connection-limit="form.connectionLimit"
                    v-model:slots="form.slots"
                    :shared="form.shared"
                    :max-limit="maxConnectionLimit"
                  />
                </section>
                <label>提取码（可选）</label>
                <div class="field">
                  <input
                    inputmode="numeric"
                    maxlength="6"
                    pattern="[0-9]{6}"
                    v-model="form.code"
                    placeholder="留空或输入六位数字"
                  /><button type="button" class="link" @click="makeCode">
                    随机生成
                  </button>
                </div>
                <p class="minor">
                  {{
                    form.code
                      ? "已设置提取码，仅可通过网页验证领取。"
                      : form.shared
                        ? "客户端扫码请选择「直接导入」。如需玩家自行选择客户端，可发送网页领取链接。"
                        : "直接导入和网页领取共用次数。每位访客请单独创建分享。"
                  }}授权生效或中断时，其他访客可能短暂重连。
                </p>
              </div>
            </div>
          </template>
          <template v-else-if="modal === 'scan'">
            <p>为「{{ target.name }}」生成网页领取链接和客户端导入码。沿用原邀请的有效期和领取规则。</p>
            <p class="warning">
              上次补发的链接和二维码将失效。首次创建的邀请和已领取的订阅继续有效。
            </p>
          </template>
          <p class="warning" v-else>
            {{
              modal === "disable"
                ? "停用「" +
                  target.name +
                  "」将立即注销该用户的分享、订阅和节点凭据。此操作不可恢复。"
                : "撤销「" +
                  target.name +
                  "」的临时链接？已经兑换的个人订阅仍可正常使用。"
            }}
          </p>
          <div class="actions">
            <button type="button" @click="close">取消</button
            ><button
              :disabled="busy"
              :class="['create', 'scan'].includes(modal) ? 'primary' : 'danger'"
            >
              {{
                modal === "create"
                  ? "生成临时链接"
                  : modal === "scan"
                    ? "确认补发"
                    : labels[modal]
              }}
            </button>
          </div>
        </template>
        <p class="err" v-if="error">{{ error }}</p>
      </form>
    </div>
  </template>
  <div class="toast" v-if="toast">{{ toast }}</div>
</template>
