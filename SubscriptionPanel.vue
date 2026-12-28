<!-- 仅在管理员打开此页时读取一条长期订阅，离开标签页即卸载链接和二维码。 -->
<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { ArrowUpRight, Copy, Download, Image, Plus, RefreshCw, Smartphone } from "@lucide/vue";
import { clients } from "./clients";
import { at } from "./plans";

interface SubscriptionView {
  client: string;
  selected: number;
  items: { id: number; source: string; created: number }[];
  allowed: boolean;
  legacy: number;
  link?: { url: string; install: string; qr: string };
}

const props = defineProps<{
  id: number;
  platform: string;
  request: (path: string, data: Record<string, unknown>) => Promise<SubscriptionView>;
}>();
const emit = defineEmits<{ copy: [value: string] }>();
const view = ref<SubscriptionView>();
const pending = ref(false);
const confirmAdd = ref(false);
const error = ref("");
const message = ref("");
const formats = Object.keys(clients).filter((key) => key !== "auto");
const title = computed(() => clients[view.value?.client || ""]?.split(" · ")[1]);

// 选择器只传授权、客户端和记录编号，新增操作必须单独确认。
async function load(client = "", subscriptionID = 0, action = "view") {
  if (pending.value) return;
  pending.value = true;
  error.value = "";
  message.value = "";
  confirmAdd.value = false;
  try {
    view.value = await props.request("subscriptions", {
      id: props.id, platform: client, subscriptionID, action,
    });
    if (action === "add") message.value = "新订阅已生成，原有订阅继续有效。";
  } catch (e: any) {
    error.value = e.message || "无法读取订阅，请重试";
    view.value = undefined;
  } finally {
    pending.value = false;
  }
}

// 从服务端返回的本地 PNG 直接复制图片，浏览器不支持时仍可下载。
async function copyQR() {
  const img = view.value?.link?.qr;
  if (!img) return;
  try {
    const bytes = Uint8Array.from(atob(img.split(",")[1]), (c) => c.charCodeAt(0));
    const png = new Blob([bytes], { type: "image/png" });
    await navigator.clipboard.write([new ClipboardItem({ "image/png": png })]);
    message.value = "二维码图片已复制。";
  } catch {
    message.value = "浏览器未允许复制图片，请点「保存二维码」。";
  }
}

// 标签页打开时才申请数据，后台列表和其他弹窗不预取令牌。
onMounted(() => load());
</script>

<template>
  <section class="subscriptions" :aria-busy="pending">
    <p v-if="pending" role="status">正在读取订阅…</p>
    <template v-else-if="error">
      <p class="err" role="alert">{{ error }}</p>
      <button type="button" class="full" @click="load()"><RefreshCw />重新读取</button>
    </template>
    <template v-else-if="view">
      <div class="sub-header">
        <label for="sub-client" v-if="platform === 'auto'">客户端</label>
        <select v-if="platform === 'auto'" id="sub-client" :value="view.client"
          :disabled="confirmAdd" @change="load(($event.target as HTMLSelectElement).value)">
          <option v-for="id in formats" :key="id" :value="id">{{ clients[id] }}</option>
        </select>
        <strong v-else><Smartphone />{{ clients[view.client] }}</strong>
        <button class="link" v-if="view.allowed && !confirmAdd" type="button"
          @click="confirmAdd = true"><Plus />新增订阅</button>
      </div>
      <div class="confirm-action" v-if="confirmAdd">
        <p>为 {{ clients[view.client] }} 新增一个长期订阅地址？</p>
        <p class="minor">现有设备继续使用原地址。新旧地址共用同一份授权、使用期限和流量，不占用邀请次数。</p>
        <div class="actions">
          <button type="button" @click="confirmAdd = false">取消</button>
          <button type="button" class="primary" @click="load(view.client, 0, 'add')">确认新增</button>
        </div>
      </div>
      <template v-else>
        <p v-if="!view.allowed" class="warning">当前授权不可用，恢复授权后可继续使用已签发的订阅。</p>
        <p v-if="view.legacy" class="sub-note">
          旧链接无法还原。{{ view.link ? "下方地址与旧链接共用授权，原设备无需重新导入。" : "恢复授权后再查看，即可补签可复制的地址。" }}
        </p>
        <template v-if="view.link">
          <label for="sub-record" class="sub-label">长期订阅 · {{ view.items.length }} 条可查看</label>
          <select id="sub-record" :value="view.selected"
            @change="load(view.client, Number(($event.target as HTMLSelectElement).value))">
            <option v-for="item in view.items" :value="item.id" :key="item.id">
              #{{ item.id }} · {{ item.source }} · {{ at(item.created) }}
            </option>
          </select>
          <div class="qr sub-qr"><img :src="view.link.qr" :alt="title + ' 订阅二维码'" /></div>
          <div class="sub-caption">
            <a v-if="view.link.install" :href="view.link.install">一键导入 {{ title }} <ArrowUpRight /></a>
            <span v-else>请使用支持节点订阅的客户端导入</span>
          </div>
          <input class="sub-url" aria-label="长期订阅地址" readonly :value="view.link.url"
            @focus="($event.target as HTMLInputElement).select()" />
          <div class="actions sub-actions">
            <button class="primary" type="button" @click="emit('copy', view.link.url)"><Copy />复制链接</button>
            <button type="button" @click="copyQR"><Image />复制二维码</button>
            <a :href="view.link.qr" class="btn" :download="'NodeHub-' + view.client + '-' + view.selected + '.png'">
              <Download />保存二维码
            </a>
          </div>
          <p v-if="message" class="sub-note" role="status">{{ message }}</p>
          <p class="minor">仅向受信任的设备提供订阅。临时邀请过期不影响此链接，重置凭据或永久停用会使所有旧地址失效。</p>
        </template>
        <p v-else-if="view.allowed" class="minor">该客户端暂无长期订阅。点「新增订阅」即可生成，不影响已导入的配置。</p>
      </template>
    </template>
  </section>
</template>
