<script setup lang="ts">
import { FileQuestion } from 'lucide-vue-next'
import Empty from '../components/ui/Empty.vue'
</script>

<template>
  <div class="page">
    <Empty :icon="FileQuestion" text="没有这个页面"><RouterLink to="/home" class="btn">回到首页</RouterLink></Empty>
  </div>
</template>
