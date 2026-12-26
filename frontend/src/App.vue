<script setup lang="ts">
import { onMounted } from 'vue'
import { state, actions } from './store'
import Login from './components/Login.vue'
import Shell from './components/Shell.vue'

onMounted(() => actions.init())
</script>

<template>
  <div v-if="state.loading" class="cm-login">
    <div class="cm-loading">
      <img src="/ship-badge-128.png" width="44" height="44" alt="Ship badge" />
      <span>INITIALIZING BRIDGE…</span>
    </div>
  </div>
  <Login v-else-if="!state.me" />
  <Shell v-else />
</template>
