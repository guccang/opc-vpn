<!-- 仅管理员主动展开时读取当前共享组的实时来源，关闭时清空。 -->
<script setup lang="ts">
import { onUnmounted, ref } from "vue";
import { at, bytes } from "./plans";

interface Peer {
  id: number;
  addr: string;
  connections: number;
  up: number;
  down: number;
  last: number;
}
const props = defineProps<{
  id: number;
  request: (path: string, data: Record<string, unknown>) => Promise<{items: Peer[]}>;
}>();
const emit = defineEmits<{ history: [] }>();
const expanded = ref(false);
const rows = ref<Peer[]>([]);
const error = ref("");
const busy = ref(false);
const selected = ref<Peer>();
const message = ref("");

// 自动刷新时保留正在确认的条目，断开时使用本次上线编号，防止地址复用。
async function update(peerID = 0) {
  if (!expanded.value || busy.value || (!peerID && selected.value)) return;
  busy.value = true;
  error.value = "";
  try {
    const response = await props.request("peers", {
      id: props.id, peerID, action: peerID ? "kick" : "view",
    });
    if (expanded.value) rows.value = response.items;
    if (peerID) message.value = "名额已释放。客户端可能自动重新连接。";
  } catch (e: any) {
    error.value = e.message || "无法获取在线 IP";
    rows.value = [];
  } finally {
    if (peerID) selected.value = undefined;
    busy.value = false;
  }
}
// 关闭明细后销毁本地地址列表。
function toggle() {
  expanded.value = !expanded.value;
  selected.value = undefined;
  rows.value = [];
  message.value = "";
  if (expanded.value) update();
}
// 隐藏页面不轮询，离开当前标签页时注销定时器。
const timer = setInterval(() => {
  if (!document.hidden) update();
}, 3000);
onUnmounted(() => clearInterval(timer));
</script>
<template>
  <div class="ip-panel">
    <div class="row">
      <button type="button" class="link" :aria-expanded="expanded" @click="toggle">
        {{ expanded ? "收起 IP 明细" : "查看 IP 明细" }}
      </button>
      <button type="button" class="link" @click="emit('history')">IP 流量排行 →</button>
    </div>
    <template v-if="expanded">
      <p class="minor">这里显示本次占用期间的流量和最近活动。来源 IP 的每日用量保留 90 天，可在「历史流量」查看。</p>
      <p v-if="error" class="err" role="alert">{{ error }}</p>
      <p v-if="message" class="sub-note" role="status">{{ message }}</p>
      <div v-if="selected" class="confirm-action">
        <p>释放 {{ selected.addr }} 的名额并断开该 IP 在本组的全部连接？同一出口下的设备都会受影响，之后仍可连接。</p>
        <div class="actions">
          <button type="button" :disabled="busy" @click="selected = undefined">取消</button>
          <button type="button" class="red" :disabled="busy" @click="update(selected.id)">确认释放</button>
        </div>
      </div>
      <p v-else-if="!error && !rows.length" class="minor">{{ busy ? "正在读取…" : "当前没有占用名额的 IP。" }}</p>
      <div v-else class="ip-rows">
        <div v-for="p in rows" :key="p.id" class="ip-entry">
          <div>
            <strong>{{ p.addr }}</strong>
            <span>{{ p.connections ? p.connections + " 条连接" : "空闲保留" }} · 上传 {{ bytes(p.up) }} · 下载 {{ bytes(p.down) }}</span>
            <span>最近活动 {{ at(p.last) }}</span>
          </div>
          <button class="link" type="button" @click="selected = p; message = ''">{{ p.connections ? "断开" : "释放" }}</button>
        </div>
      </div>
    </template>
  </div>
</template>
