<script setup lang="ts">
import Icon from './SiteIcon.vue'

defineProps<{ to: string; label: string; showLabel?: boolean }>()
</script>

<template>
  <a class="chapter-cue" :href="`#${to}`" target="_self" :aria-label="showLabel ? undefined : label">
    <span v-if="showLabel">{{ label }}</span>
    <Icon name="down"/>
  </a>
</template>
