<script setup lang="ts">
const strokes = {
  arrow: 'M4 12h16m-6-6 6 6-6 6',
  external: 'M6 18 18 6M6 6h12v12',
  up: 'M12 20V4m-7 7 7-7 7 7',
  book: 'M12 6c-3-2-6-2.5-10-1.5v14c4-1 7-.5 10 1.5 3-2 6-2.5 10-1.5v-14C18 3.5 15 4 12 6Zm0 0v14',
  menu: 'M3 8h18M3 16h18',
  close: 'm5 5 14 14M5 19 19 5',
  sun: 'M17 12a5 5 0 1 1-10 0 5 5 0 1 1 10 0ZM12 2v2m0 16v2M2 12h2m16 0h2M5 5l1.4 1.4m11.2 11.2L19 19M5 19l1.4-1.4M17.6 6.4 19 5',
  moon: 'M20.8 14.2A9 9 0 0 1 9.8 3.1a9 9 0 1 0 11 11.1Z',
  pause: 'M9 6v12m6-12v12',
  play: 'M7 4.5v15L19 12Z',
  down: 'M12 4v16m-7-7 7 7 7-7',
  device: 'M3 5h18v14H3zM7 9v2m4-2v2m4-2v2M7 15h1m3 0h1m3 0h2M7 3v2m10-2v2M7 19v2m10-2v2',
  display: 'M3 4h18v13H3zM9 21h6m-3-4v4M6 12l3-3 3 3 5-5',
  filter: 'M4 5h16l-6 8v5l-4 2v-7Z',
  transform: 'M4 9h15l-4-4m5 10H5l4 4',
  alert: 'M5 16h14l-1.5-3V9a5.5 5.5 0 0 0-11 0v4ZM10 20q2 2 4 0',
  split: 'M3 12h4c6 0 4-7 10-7h4m-3-3 3 3-3 3M7 12c6 0 4 7 10 7h4m-3-3 3 3-3 3',
  check: 'M4 12l5 5L20 6',
  lock: 'M5 10h14v11H5zM8 10V7a4 4 0 0 1 8 0v3m-4 4v3',
  cloud: 'M7 18.5h10a5 5 0 1 0 .8-9.94 6.5 6.5 0 0 0-12.6 1.7A4.2 4.2 0 0 0 7 18.5Z',
  disk: 'M20 6c0 2-3.5 3.5-8 3.5S4 8 4 6s3.5-3.5 8-3.5S20 4 20 6Zm0 0v12c0 2-3.5 3.5-8 3.5S4 20 4 18V6m0 6c0 2 3.5 3.5 8 3.5s8-1.5 8-3.5',
}

defineProps<{ name: keyof typeof strokes }>()
</script>

<template>
  <svg aria-hidden="true" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">
    <path :d="strokes[name]" />
  </svg>
</template>
