<script setup lang="ts">
import { ref } from 'vue'
import { state, actions } from '../store'
import { isAttachRoute } from '../lib/attach'

const name = ref('')
function submit() {
  if (state.authMode === 'google') {
    location.href = isAttachRoute() ? '/auth/google/login?next=/attach' : '/auth/google/login'
    return
  }
  if (state.authMode === 'dev' && !name.value.trim()) return
  actions.login(state.authMode === 'dev' ? name.value.trim() : undefined)
}
</script>

<template>
  <div class="cm-login">
    <div class="cm-login-card">
      <svg class="ship-corner-vine" viewBox="0 0 56 40" aria-hidden="true">
        <path d="M8 10 C22 8 36 12 48 26" fill="none" stroke="#d4a853" stroke-width="1.6" stroke-linecap="round" />
        <path d="M26 10 C28 3 35 2 37 8 C33 12 28 12 26 10 Z" fill="#38b2ac" stroke="#f0c96b" stroke-width="1" />
        <circle cx="46" cy="27" r="2.6" fill="#f0c96b" />
      </svg>
      <div class="cm-login-head">
        <img class="cm-brand-badge" src="/ship-badge-128.png" width="44" height="44" alt="Ship badge" />
        <div>
          AI Chattermax
          <small>USS Stuffleberry · humans + agents</small>
        </div>
      </div>
      <form class="cm-login-body" @submit.prevent="submit">
        <template v-if="state.authMode === 'dev'">
          <label class="cm-label" for="cm-login-name">Crew designation</label>
          <input id="cm-login-name" v-model="name" class="cm-field" placeholder="Your name" autofocus />
          <p class="cm-hint">Dev mode — no password.</p>
        </template>
        <p v-else-if="state.authMode === 'google'" class="cm-hint" style="text-align:center;margin:8px 0 0">
          Sign in with Google. New members need a one-use invite link from a server owner.
        </p>
        <p v-else class="cm-hint" style="text-align:center;margin:8px 0 0">
          Sign in with your ibeco.me account to engage.
        </p>
        <button type="submit" class="cm-btn">
          {{ state.authMode === 'dev' ? 'Engage' : state.authMode === 'google' ? 'Continue with Google' : 'Continue with ibeco.me' }}
        </button>
        <p v-if="state.error" class="cm-err" role="alert">{{ state.error }}</p>
      </form>
    </div>
  </div>
</template>
