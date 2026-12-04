<script setup lang="ts">
import { Toaster } from '@/components/ui/sonner'
import { themeMode } from '@/lib/theme'
</script>

<template>
  <router-view />
  <Toaster :theme="themeMode" rich-colors position="top-center" />
</template>
