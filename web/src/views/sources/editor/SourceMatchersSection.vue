<script setup lang="ts">
import {
  CircleCheckIcon,
  CircleXIcon,
  PlusIcon,
  RouteIcon,
  Trash2Icon,
  Undo2Icon,
} from '@lucide/vue'
import { nextTick, onBeforeUnmount, shallowRef, watch } from 'vue'
import { toast } from 'vue-sonner'

import FormField from '@/components/FormField.vue'
import HintText from '@/components/HintText.vue'
import IconTile from '@/components/IconTile.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import type { MatcherDoc } from '@/types'

export interface EditorMatcher extends MatcherDoc {
  _uid: string
}

const matchers = defineModel<EditorMatcher[]>({ required: true })

defineProps<{
  errors: Record<string, string>
  results: Record<string, { matched: boolean; reason?: string }>
}>()

const methods = ['', 'GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD', 'OPTIONS']
let localUid = 0
const newUid = () => `m-new-${++localUid}`

const snapshotOf = (list: EditorMatcher[]) =>
  JSON.stringify(list.map(({ name, host, path, method }) => ({ name, host, path, method })))

const removed = shallowRef<{
  index: number
  label: string
  item: EditorMatcher
  toastId: string | number
  snapshot: string
} | null>(null)

function dropRemoved() {
  if (!removed.value) return
  toast.dismiss(removed.value.toastId)
  removed.value = null
}

async function addMatcher() {
  dropRemoved()
  matchers.value.push({
    _uid: newUid(),
    name: `rule${matchers.value.length + 1}`,
    host: '',
    path: '',
    method: '',
  })
  const idx = matchers.value.length - 1
  await nextTick()
  const el = document.getElementById(`m-host-${idx}`)
  el?.closest('[data-item]')?.scrollIntoView({ block: 'nearest' })
  el?.focus({ preventScroll: true })
}

async function removeMatcher(i: number) {
  if (matchers.value.length <= 1) {
    toast.info('至少保留一条匹配规则')
    return
  }
  dropRemoved()
  const [item] = matchers.value.splice(i, 1)
  const label = item.name.trim() ? `匹配规则「${item.name.trim()}」` : '匹配规则'
  const toastId = toast(`已删除${label}`, {
    action: { label: '撤销', onClick: () => void undoRemove() },
  })
  removed.value = { index: i, label, item, toastId, snapshot: snapshotOf(matchers.value) }
  await nextTick()
  document.getElementById('undo-matcher')?.focus()
}

async function undoRemove() {
  const r = removed.value
  if (!r) return
  dropRemoved()
  const at = Math.min(r.index, matchers.value.length)
  matchers.value.splice(at, 0, r.item)
  await nextTick()
  document.getElementById(`m-del-${at}`)?.focus()
}

watch(
  () => snapshotOf(matchers.value),
  (s) => {
    if (s !== removed.value?.snapshot) dropRemoved()
  },
)
onBeforeUnmount(dropRemoved)
</script>

<template>
  <section class="grid gap-4">
    <div class="flex flex-wrap items-center justify-between gap-2 border-b pb-2">
      <div class="grid gap-0.5">
        <h3 class="text-sm font-semibold">请求匹配</h3>
        <p class="text-muted-foreground text-xs">
          命中任一匹配规则的请求进入字段读取；匹配规则的域名写入订阅的 MITM 列表
        </p>
      </div>
      <span class="text-muted-foreground text-xs tabular-nums"
        >{{ matchers.length }} 条匹配规则</span
      >
    </div>

    <HintText v-if="!matchers.length">
      至少配置一条匹配规则，用于指定读取哪个域名的请求。
    </HintText>

    <template v-for="(m, i) in matchers" :key="m._uid">
      <div
        v-if="removed && removed.index === i"
        class="flex items-center gap-3 rounded-xl border border-dashed px-4 py-2 text-sm"
      >
        <span class="text-muted-foreground mr-auto min-w-0 wrap-anywhere"
          >已删除{{ removed.label }}</span
        >
        <Button id="undo-matcher" variant="outline" size="sm" class="shrink-0" @click="undoRemove">
          <Undo2Icon /> 撤销
        </Button>
      </div>

      <div data-item class="grid gap-4 rounded-xl border p-4">
        <div class="flex flex-wrap items-center gap-2">
          <IconTile :icon="RouteIcon" size="sm" />
          <span class="min-w-0 font-mono text-sm font-medium [overflow-wrap:anywhere]">{{
            m.name || '未命名'
          }}</span>
          <template v-if="results[m._uid]">
            <StatusBadge v-if="results[m._uid].matched" tone="success" :icon="CircleCheckIcon"
              >样例命中</StatusBadge
            >
            <StatusBadge v-else tone="neutral" :icon="CircleXIcon"
              >未命中：{{ results[m._uid].reason }}</StatusBadge
            >
          </template>
          <!-- 仅剩一条时不可删除：保留可聚焦与可点击，点击时说明原因 -->
          <Button
            :id="`m-del-${i}`"
            variant="ghost"
            size="icon-sm"
            class="ml-auto aria-disabled:cursor-not-allowed aria-disabled:opacity-50"
            aria-label="删除匹配规则"
            :aria-disabled="matchers.length <= 1 || undefined"
            :title="matchers.length <= 1 ? '至少保留一条匹配规则' : undefined"
            @click="removeMatcher(i)"
          >
            <Trash2Icon />
          </Button>
        </div>

        <div class="grid gap-4 sm:grid-cols-[1fr_2fr]">
          <FormField
            label="名称"
            :for="`m-name-${i}`"
            :error="errors[`matchers[${i}].name`]"
            hint="字段通过该名称指定所属的匹配规则"
          >
            <Input :id="`m-name-${i}`" v-model="m.name" class="font-mono" />
          </FormField>
          <FormField
            label="域名"
            :for="`m-host-${i}`"
            :error="errors[`matchers[${i}].host`]"
            hint="精确域名，或以 *.example.com 形式通配子域名"
          >
            <Input
              :id="`m-host-${i}`"
              v-model="m.host"
              class="font-mono"
              placeholder="api.example.com"
            />
          </FormField>
          <FormField
            label="请求方法"
            :for="`m-method-${i}`"
            :error="errors[`matchers[${i}].method`]"
          >
            <NativeSelect :id="`m-method-${i}`" v-model="m.method" class="w-full">
              <NativeSelectOption v-for="x in methods" :key="x" :value="x">{{
                x || '任意'
              }}</NativeSelectOption>
            </NativeSelect>
          </FormField>
          <FormField
            label="路径"
            :for="`m-path-${i}`"
            :error="errors[`matchers[${i}].path`]"
            optional
            hint="正则表达式，仅匹配路径（不含查询参数）；留空表示匹配全部路径"
          >
            <Input
              :id="`m-path-${i}`"
              v-model="m.path"
              class="font-mono"
              placeholder="^/api/user/"
            />
          </FormField>
        </div>
      </div>
    </template>

    <div
      v-if="removed && removed.index === matchers.length"
      class="flex items-center gap-3 rounded-xl border border-dashed px-4 py-2 text-sm"
    >
      <span class="text-muted-foreground mr-auto min-w-0 wrap-anywhere"
        >已删除{{ removed.label }}</span
      >
      <Button id="undo-matcher" variant="outline" size="sm" class="shrink-0" @click="undoRemove">
        <Undo2Icon /> 撤销
      </Button>
    </div>

    <div class="grid justify-items-start gap-1.5">
      <Button id="add-matcher" variant="outline" @click="addMatcher">
        <PlusIcon /> 添加匹配规则
      </Button>
      <p v-if="errors.matchers" class="text-destructive text-xs">{{ errors.matchers }}</p>
    </div>
  </section>
</template>
