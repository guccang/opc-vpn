<!-- 单个访客的管理弹窗。修改期限和额度保留原有订阅与节点凭据。 -->
<script setup lang="ts">
import { computed, ref } from "vue";
import {
  ArrowUp,
  ArrowDown,
  CalendarClock,
  Plus,
  RotateCcw,
  Pause,
  Play,
  Settings2,
  History,
  X,
  Activity,
  QrCode,
} from "@lucide/vue";
import PeerPanel from "./PeerPanel.vue";
import IPHistory from "./IPHistory.vue";
import PlanFields from "./PlanFields.vue";
import SubscriptionPanel from "./SubscriptionPanel.vue";
import {
  at,
  bytes,
  cycles,
  draft,
  GB,
  percent,
  states,
  type Plan,
  type Occupancy,
  type Usage,
} from "./plans";
const props = defineProps<{
  id: number;
  platform: string;
  request: (path: string, data: Record<string, unknown>) => Promise<any>;
  name: string;
  limit: number;
  maxLimit: number;
  occupancy: Occupancy | null;
  plan: Plan;
  usage: Usage;
  busy: boolean;
  error: string;
  now: number;
}>();
const emit = defineEmits<{
  close: [];
  copy: [value: string];
  send: [data: Record<string, unknown>];
  other: [op: string];
  resetError: [];
}>();
const tab = ref("overview");
const action = ref("");
const amount = ref<number>(0);
const edit = ref(draft(props.plan));
const limitDraft = ref(props.limit);
const slotsDraft = ref({ ...props.plan.slots });
const byIP = computed(() => props.plan.slots.mode === "ip");
const full = computed(() => byIP.value
  ? (props.occupancy?.held ?? 0) >= props.plan.slots.maxIPs
  : (props.occupancy?.connections ?? 0) >= props.limit);
const total = computed(() => props.plan.up + props.plan.down);
const labels: Record<string, string> = {
  pause: "暂停授权",
  resume: "恢复授权",
  renew: "续期",
  topup: "增加额度",
  clear: "清零本期流量",
};
// 每次只进行一种操作，确认前不修改授权。
function choose(key: string) {
  action.value = key;
  amount.value = key === "renew" ? 30 : 10;
  emit("resetError");
}
// 返回概览或切换标签，切换时恢复已保存的数值。
function section(key: string) {
  edit.value = draft(props.plan);
  limitDraft.value = props.limit;
  slotsDraft.value = { ...props.plan.slots };
  choose("");
  tab.value = key;
}
// 向后台提交当前操作，避免清零和编辑表单相互影响。
function submit() {
  if (props.busy || props.plan.state === "disabled") return;
  if (tab.value === "edit")
    emit("send", {
      action: "save",
      policy: edit.value,
      slots: props.limit ? slotsDraft.value : undefined,
      connectionLimit: props.limit ? limitDraft.value : undefined,
    });
  else if (action.value)
    emit("send", {
      action: action.value,
      amount:
        action.value === "topup" ? Math.round(amount.value * GB) : amount.value,
    });
}
</script>
<template>
  <form
    class="dialog plan-dialog"
    role="dialog"
    aria-modal="true"
    aria-label="管理授权"
    @submit.prevent="submit"
  >
    <div class="row title">
      <div>
        <h2>{{ name }}</h2>
        <p>
          授权管理 ·
          <b :class="{ red: ['exhausted', 'expired'].includes(plan.state) }">{{
            states[plan.state]
          }}</b>
        </p>
      </div>
      <button
        type="button"
        class="icon"
        @click="emit('close')"
        aria-label="关闭"
      >
        <X />
      </button>
    </div>
    <div class="segments plan-sections">
      <button
        type="button"
        :disabled="busy"
        :class="{ chosen: tab === 'overview' }"
        @click="section('overview')"
      >
        <Activity />用量概览
      </button>
      <button
        type="button"
        v-if="plan.state !== 'disabled'"
        :disabled="busy"
        :class="{ chosen: tab === 'subscriptions' }"
        @click="section('subscriptions')"
      >
        <QrCode />查看订阅
      </button>
      <button
        type="button"
        v-if="plan.state !== 'disabled'"
        :disabled="busy"
        :class="{ chosen: tab === 'edit' }"
        @click="section('edit')"
      >
        <Settings2 />修改限制
      </button>
      <button
        type="button"
        :disabled="busy"
        :class="{ chosen: tab === 'history' || tab === 'ip-history' }"
        @click="section('history')"
      >
        <History />历史流量
      </button>
    </div>
    <template v-if="tab === 'overview'">
      <div class="usage-box">
        <div class="usage-top">
          <span>本期已用</span
          ><b
            >{{ bytes(total) }}
            <small>/ {{ plan.cap ? bytes(plan.cap) : "不限" }}</small></b
          >
        </div>
        <progress
          v-if="plan.cap"
          :value="percent(plan)"
          max="100"
          :class="{ low: percent(plan) >= 90 }"
        ></progress>
        <div class="directions">
          <span><ArrowUp />上传 {{ bytes(plan.up) }}</span
          ><span><ArrowDown />下载 {{ bytes(plan.down) }}</span>
        </div>
      </div>
      <dl class="facts">
        <template v-if="limit">
          <dt>{{ byIP ? "公网 IP 名额" : "共享并发连接" }}</dt>
          <dd :class="{ red: full }">
            <template v-if="byIP">{{ occupancy?.held ?? "—" }} / {{ plan.slots.maxIPs }} 个</template>
            <template v-else>{{ occupancy?.connections ?? "—" }} / {{ limit }} 条</template>
            {{ full ? " · 已满" : "" }}
          </dd>
          <dt>在线 IP</dt>
          <dd>{{ occupancy?.online ?? "—" }} 个 · {{ occupancy?.connections ?? "—" }} 条连接</dd>
        </template>
        <dt>生效时间</dt>
        <dd>
          {{
            plan.starts
              ? at(plan.starts)
              : plan.activated
                ? at(plan.activated)
                : "首次兑换"
          }}
        </dd>
        <dt>授权到期</dt>
        <dd>
          {{
            plan.until
              ? at(plan.until)
              : plan.days
                ? "激活后 " + plan.days + " 天"
                : "永久"
          }}
        </dd>
        <dt>剩余流量</dt>
        <dd>{{ plan.cap ? bytes(Math.max(0, plan.cap - total)) : "不限" }}</dd>
        <dt>下次重置</dt>
        <dd>{{ plan.nextReset ? at(plan.nextReset) : cycles[plan.reset] }}</dd>
        <dt>最近连接</dt>
        <dd>{{ plan.last ? at(plan.last) : "暂无记录" }}</dd>
      </dl>
      <p v-if="limit" class="minor">
        <template v-if="byIP">每 IP {{ plan.slots.perIP ? "最多 " + plan.slots.perIP + " 条连接" : "连接数不限" }}。全部断开后保留名额 {{ plan.slots.idle }} 秒，名额已满时已占用的 IP 仍可连接。</template>
        <template v-else>TCP 按连接、UDP 按会话计数，满额时拒绝新连接。</template>
      </p>
      <PeerPanel v-if="limit && plan.state === 'active'" :id="id" :request="request" @history="section('ip-history')" />
      <template v-if="plan.state !== 'disabled'">
        <p
          v-if="
            plan.paused ||
            (plan.until && plan.until <= now) ||
            (plan.cap && total >= plan.cap)
          "
          class="warning"
        >
          {{ plan.paused ? "已手动暂停。" : ""
          }}{{ plan.until && plan.until <= now ? "授权已到期，请续期。" : ""
          }}{{
            plan.cap && total >= plan.cap
              ? "额度已用完，请增加额度或清零。"
              : ""
          }}
        </p>
        <template v-if="!action">
          <div class="manage-grid">
            <button
              type="button"
              v-if="plan.days || plan.until"
              @click="choose('renew')"
            >
              <CalendarClock />续期
            </button>
            <button type="button" v-if="plan.cap" @click="choose('topup')">
              <Plus />增加额度
            </button>
            <button type="button" @click="choose('clear')">
              <RotateCcw />清零本期流量
            </button>
            <button
              type="button"
              @click="choose(plan.paused ? 'resume' : 'pause')"
            >
              <component :is="plan.paused ? Play : Pause" />{{
                plan.paused ? "恢复授权" : "暂停授权"
              }}
            </button>
          </div>
          <p class="minor">
            在「修改限制」中设置期限、流量{{ limit ? "和并发上限" : "" }}。暂停可恢复，停用会永久注销凭据。
          </p>
          <div class="manage-more">
            <button
              type="button"
              class="link"
              @click="emit('other', 'replace')"
            >
              重置凭据
            </button>
            <button
              type="button"
              class="link red"
              @click="emit('other', 'disable')"
            >
              永久停用
            </button>
          </div></template
        >
        <template v-else>
          <div class="confirm-action">
            <template v-if="action === 'renew' || action === 'topup'">
              <label for="amount">{{
                action === "renew" ? "续期天数" : "增加流量（GB）"
              }}</label>
              <input
                id="amount"
                type="number"
                v-model.number="amount"
                :min="action === 'renew' ? 1 : 0.000001"
                :max="action === 'renew' ? 3650 : 1000000"
                :step="action === 'renew' ? 1 : 'any'"
                required
              />
              <p>
                {{
                  action === "renew"
                    ? "从原到期日顺延。已过期的授权从现在起算，待领取的相对期限直接增加天数。"
                    : "追加后总配额为 " +
                      bytes(plan.cap + Math.round(Number(amount) * GB)) +
                      "，后续周期也沿用新额度。"
                }}
              </p>
            </template>
            <p v-else-if="action === 'clear'">
              本期已用流量将归零，历史用量与下次重置时间保留。
            </p>
            <p v-else>
              {{
                action === "pause"
                  ? "暂停后订阅和已导入的配置将无法使用，授权期限继续计算。"
                  : "解除手动暂停后，仍须满足授权时间和流量条件。"
              }}
            </p>
            <div class="actions">
              <button type="button" :disabled="busy" @click="choose('')">
                取消
              </button>
              <button :disabled="busy" class="primary">
                确认{{ labels[action] }}
              </button>
            </div>
          </div>
        </template>
      </template>
    </template>
    <template v-else-if="tab === 'subscriptions'">
      <p v-if="plan.state === 'pending'" class="minor">
        尚未领取，请先使用邀请完成首次领取，之后即可在这里查看长期订阅。
      </p>
      <SubscriptionPanel v-else :id="id" :platform="platform" :request="request" @copy="emit('copy', $event)" />
    </template>
    <template v-else-if="tab === 'edit'">
      <PlanFields
        v-model="edit"
        v-model:connection-limit="limitDraft"
        v-model:slots="slotsDraft"
        :activated="plan.activated"
        :shared="limit > 0"
        :max-limit="maxLimit"
      />
      <p v-if="limit && (slotsDraft.mode !== plan.slots.mode || limitDraft < limit || slotsDraft.maxIPs < plan.slots.maxIPs)" class="minor">
        切换模式或调低上限会保留现有连接。新连接立即按新规则判断，原设备无需重新导入。
      </p>
      <p
        class="warning"
        v-if="
          (edit.cap && edit.cap <= total) || (edit.until && edit.until <= now)
        "
      >
        按此设置保存后，用户将无法连接。
      </p>
      <p class="minor">保留现有用量与凭据。调整后仍遵守手动暂停状态。</p>
      <div class="actions">
        <button type="button" @click="section('overview')">返回概览</button>
        <button :disabled="busy" class="primary">保存限制</button>
      </div>
    </template>
    <div v-else-if="limit" class="segments history-modes" aria-label="历史流量分类">
      <button type="button" :class="{ chosen: tab === 'history' }" :aria-pressed="tab === 'history'" @click="section('history')">全组用量</button>
      <button type="button" :class="{ chosen: tab === 'ip-history' }" :aria-pressed="tab === 'ip-history'" @click="section('ip-history')">IP 流量排行</button>
    </div>
    <IPHistory v-if="limit && tab === 'ip-history'" :id="id" :request="request" />
    <template v-if="tab === 'history'">
      <div class="usage-box">
        <div class="usage-top">
          历史累计<b>{{ bytes(usage.total.up + usage.total.down) }}</b>
        </div>
        <div class="directions">
          <span><ArrowUp />上传 {{ bytes(usage.total.up) }}</span
          ><span><ArrowDown />下载 {{ bytes(usage.total.down) }}</span>
        </div>
      </div>
      <p class="minor">
        按北京时间汇总，显示最近 90 个有流量的日期。仅统计计量功能上线后的数据。
      </p>
      <div class="history-scroll" v-if="usage.days.length">
        <table>
          <thead>
            <tr>
              <th>日期</th>
              <th>上传</th>
              <th>下载</th>
              <th>合计</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="d in usage.days" :key="d.date">
              <td>{{ d.date }}</td>
              <td>{{ bytes(d.up) }}</td>
              <td>{{ bytes(d.down) }}</td>
              <td>{{ bytes(d.up + d.down) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="empty-history">暂无流量记录</p>
    </template>
    <p v-if="error" class="err" role="alert">{{ error }}</p>
  </form>
</template>
