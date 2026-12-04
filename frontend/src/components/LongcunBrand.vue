<template>
  <span class="longcun-brand" :class="{ 'longcun-brand--on-dark': onDarkBackground }">
    <img class="longcun-brand__mark" src="@/assets/img/longcun-blue.svg" alt="" />
    <img class="longcun-brand__mark longcun-brand__mark--white" src="@/assets/img/longcun-white.svg" alt="" />
    <span class="longcun-brand__name">龙存知识库</span>
  </span>
</template>

<script setup lang="ts">
defineProps<{ onDarkBackground?: boolean }>();
</script>

<style>
.longcun-brand {
  display: inline-flex;
  align-items: center;
  min-width: 0;
  gap: 6px;
  color: var(--td-text-color-primary);
  font-size: var(--brand-text-size, 14px);
  font-weight: 700;
  line-height: 1.2;
}

.longcun-brand--on-dark {
  color: #fff;
}

.longcun-brand__mark {
  display: block;
  width: var(--brand-icon-size, 28px);
  height: var(--brand-icon-size, 28px);
  flex: none;
}

.longcun-brand__mark--white,
.longcun-brand--on-dark .longcun-brand__mark:not(.longcun-brand__mark--white),
html[theme-mode="dark"] .longcun-brand__mark:not(.longcun-brand__mark--white) {
  display: none;
}

.longcun-brand--on-dark .longcun-brand__mark--white,
html[theme-mode="dark"] .longcun-brand__mark--white {
  display: block;
}

.longcun-brand__name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>
