<!-- 先选设备，有多个客户端时再显示应用选项。 -->
<script setup lang="ts">
import { computed } from "vue";
import {
  Monitor,
  Laptop,
  Smartphone,
  Link2,
  ScanLine,
  TabletSmartphone,
  Check,
} from "@lucide/vue";
import { clients, devices } from "./clients";
const current = defineModel<string>({ required: true });
const props = defineProps<{ auto?: boolean }>();
const icons = [ScanLine, Monitor, Laptop, Smartphone, TabletSmartphone, Link2];
const group = computed(() =>
  devices.find((d) => d.ids.includes(current.value)),
);
</script>
<template>
  <div class="devices" role="group" aria-label="设备">
    <template v-for="(device, index) in devices" :key="device.title">
      <button
        type="button"
        v-if="props.auto || index !== 0"
        :class="{ chosen: device === group }"
        :aria-pressed="device === group"
        @click="current = device.ids[0]"
      >
        <component :is="icons[index]" />{{ device.title }}
      </button>
    </template>
  </div>
  <div v-if="group && group.ids.length > 1" class="app-choices">
    <button
      type="button"
      v-for="id in group.ids"
      :key="id"
      @click="current = id"
      :aria-pressed="id === current"
      :class="{ chosen: id === current }"
    >
      <Check v-if="id === current" />{{ clients[id].split(" · ")[1] }}
    </button>
  </div>
  <p class="client-summary" v-else>
    {{
      current === "auto"
        ? "生成后可切换客户端，访客也可在领取页选择。"
        : clients[current]
    }}
  </p>
</template>
