<!-- 节点码直接包含凭据，单独展示，不与临时链接混用。 -->
<script setup lang="ts">
import { computed, ref } from "vue";
import { Copy, QrCode } from "@lucide/vue";
const props = defineProps<{
  nodes: Array<{ name: string; url: string; qr: string }>;
}>();
const emit = defineEmits<{ copy: [value: string] }>();
const index = ref(0);
const node = computed(() => props.nodes[index.value]);
</script>
<template>
  <section class="node-cards" v-if="node">
    <div class="segments" v-if="nodes.length > 1">
      <button
        type="button"
        v-for="(n, i) in nodes"
        :key="n.name"
        :class="{ chosen: i === index }"
        :aria-pressed="i === index"
        @click="index = i"
      >
        {{ n.name }}
      </button>
    </div>
    <div class="qr share-qr">
      <img :src="node.qr" :alt="node.name + ' 节点码'" />
    </div>
    <div class="actions">
      <a :href="node.qr" :download="'NodeHub-' + node.name + '.png'" class="btn"
        ><QrCode />保存节点码</a
      >
      <button type="button" class="primary" @click="emit('copy', node.url)">
        <Copy />复制节点链接
      </button>
    </div>
    <p class="warning">
      这是
      {{
        node.name
      }}
      节点凭据，邀请过期后仍受时间和流量限制。请勿公开，重置或停用授权后失效。
    </p>
  </section>
</template>
