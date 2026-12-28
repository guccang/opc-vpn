<!-- 创建和修改共用条件，邀请到期时间不参与授权计算。 -->
<script setup lang="ts">
import { ref } from "vue";
import { cycles, GB, localInput, stamp, type Slots, type Terms } from "./plans";
const policy = defineModel<Terms>({ required: true });
// 与期限、流量分开传递，普通授权始终隐藏并发设置。
const connectionLimit = defineModel<number>("connectionLimit");
const slots = defineModel<Slots>("slots", { required: true });
const props = defineProps<{
  activated?: number;
  shared: boolean;
  maxLimit: number;
}>();
const dated = ref(Boolean(policy.value.starts));
const lengths = [1, 7, 30, 90];
const sizes = [1, 10, 50, 100];
const duration = ref(
  policy.value.until
    ? "date"
    : !policy.value.days
      ? "forever"
      : lengths.includes(policy.value.days)
        ? String(policy.value.days)
        : "custom",
);
const size = ref(
  !policy.value.cap
    ? "none"
    : sizes.includes(policy.value.cap / GB)
      ? String(policy.value.cap / GB)
      : "custom",
);
// 切换时间模式时丢弃已隐藏的值，防止同时提交相对期限和截止日期。
function changeTime() {
  policy.value.days =
    duration.value === "custom" ? 15 : Number(duration.value) || 0;
  policy.value.until =
    duration.value === "date"
      ? Math.max(policy.value.starts, Math.floor(Date.now() / 1000)) +
        30 * 86400
      : 0;
}
// 指定日期允许预先分发，用户到达生效时间后才能连接。
function changeStart() {
  policy.value.starts = dated.value
    ? Math.floor(Date.now() / 60000) * 60 + 3600
    : 0;
}
// 标准容量和自定义流量都换算为整数字节。
function changeSize() {
  policy.value.cap =
    size.value === "custom" ? 5 * GB : (Number(size.value) || 0) * GB;
}
</script>
<template>
  <div class="plan-fields">
    <div v-if="shared" class="slot-guide">
      <label for="slot-mode">并发限制模式</label>
      <select id="slot-mode" v-model="slots.mode">
        <option value="connections">按实际连接数</option>
        <option value="ip">按公网 IP 数</option>
      </select>
      <template v-if="slots.mode === 'ip'">
        <div class="slot-row">
          <label for="ip-max">最大在线 IP 数</label>
          <input id="ip-max" v-model.number="slots.maxIPs" type="number" min="1" :max="maxLimit" required />
        </div>
        <div class="slot-row">
          <label for="ip-cap">单 IP 连接上限</label>
          <input id="ip-cap" v-model.number="slots.perIP" type="number" min="0" max="10000" required />
        </div>
        <div class="slot-row">
          <label for="ip-idle">空闲释放（秒）</label>
          <input id="ip-idle" v-model.number="slots.idle" type="number" min="0" max="3600" required />
        </div>
        <p>同一公网 IP 在两条线路合占 1 个名额。单 IP 上限填 0 表示不限。最后一条连接断开后开始计时，填 0 立即释放。</p>
      </template>
      <template v-else>
      <div class="slot-row">
        <label for="connection-limit">并发连接上限（条）</label>
        <input
          id="connection-limit"
          v-model.number="connectionLimit"
          type="number"
          inputmode="numeric"
          min="1"
          :max="maxLimit"
          step="1"
          required
        />
      </div>
      <p>
        可填 1 至 {{ maxLimit }}。全组所有线路合计，领取不占名额。一个玩家可占多条，满额时拒绝新连接。
      </p>
      </template>
    </div>
    <div class="pair">
      <div>
        <label for="startType">起算方式</label>
        <select id="startType" v-model="dated" @change="changeStart">
          <option :value="false">
            {{ activated ? "原激活时间" : "首次兑换" }}
          </option>
          <option :value="true">指定日期</option>
        </select>
      </div>
      <div>
        <label for="duration">使用期限</label>
        <select id="duration" v-model="duration" @change="changeTime">
          <option value="forever">永久</option>
          <template v-if="!props.activated"
            ><option v-for="d in lengths" :key="d" :value="String(d)">
              {{ d }} 天
            </option>
            <option value="custom">自定义天数</option></template
          >
          <option value="date">指定截止日期</option>
        </select>
      </div>
    </div>
    <template v-if="dated"
      ><label for="startAt">生效时间</label>
      <input
        id="startAt"
        type="datetime-local"
        required
        step="1"
        max="2099-12-31T23:59:59"
        :value="localInput(policy.starts)"
        @input="
          policy.starts = stamp(($event.target as HTMLInputElement).value)
        "
    /></template>
    <template v-if="duration === 'custom'"
      ><label for="customDays">使用天数</label
      ><input
        id="customDays"
        type="number"
        min="1"
        max="3650"
        required
        v-model.number="policy.days"
    /></template>
    <template v-if="duration === 'date'"
      ><label for="endAt">截止时间</label>
      <input
        id="endAt"
        type="datetime-local"
        required
        step="1"
        max="2099-12-31T23:59:59"
        :value="localInput(policy.until)"
        @input="
          policy.until = stamp(($event.target as HTMLInputElement).value)
        "
    /></template>
    <div class="pair">
      <div>
        <label for="size">流量配额</label
        ><select id="size" v-model="size" @change="changeSize">
          <option value="none">不限制</option>
          <option v-for="n of sizes" :key="n" :value="String(n)">
            {{ n }} GB
          </option>
          <option value="custom">自定义</option>
        </select>
      </div>
      <div>
        <label for="cycle">流量重置</label
        ><select id="cycle" v-model="policy.reset">
          <option v-for="(label, key) in cycles" :value="key" :key="key">
            {{ label }}
          </option>
        </select>
      </div>
    </div>
    <template v-if="size === 'custom'"
      ><label for="customCap">自定义流量（GB）</label>
      <input
        id="customCap"
        type="number"
        min="0.000001"
        step="any"
        max="1000000"
        required
        :value="policy.cap / GB"
        @input="
          policy.cap = Math.round(
            Number(($event.target as HTMLInputElement).value) * GB,
          )
        "
    /></template>
    <p class="minor">
      各设备、各线路的上传和下载合并计算。到期或超额自动暂停。{{
        policy.reset === "monthly"
          ? "每月 1 日北京时间 00:00 清零。"
          : policy.reset === "30d"
            ? "从起算时间每 30 天清零。"
            : ""
      }}
    </p>
    <p v-if="dated" class="minor">可在生效前领取。指定时间按本机时区填写。</p>
  </div>
</template>
