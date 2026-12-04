<script setup lang="ts">
import { FlaskConicalIcon, PlusIcon, Trash2Icon, Undo2Icon, VariableIcon } from '@lucide/vue'
import { nextTick, onBeforeUnmount, shallowRef, watch } from 'vue'
import { toast } from 'vue-sonner'

import FormField from '@/components/FormField.vue'
import HintText from '@/components/HintText.vue'
import IconTile from '@/components/IconTile.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import type { FieldDoc, OutputDoc, TryValue } from '@/types'

export interface EditorOutput extends OutputDoc {
  _uid: string
}

const outputs = defineModel<EditorOutput[]>({ required: true })

const props = defineProps<{
  fields: FieldDoc[]
  errors: Record<string, string>
  outputResults: Record<string, TryValue>
}>()

const examples = {
  ref: '{{.字段名}}',
  output: 'pt_key={{.pt_key}};pt_pin={{.pt_pin}};',
}

function insertVar(i: number, key: string) {
  outputs.value[i].template += '{{.' + key + '}}'
}

function outputResult(name: string): TryValue | undefined {
  const key = name.trim()
  return key ? props.outputResults[key] : undefined
}

let localUid = 0
const newUid = () => `o-new-${++localUid}`
const snapshotOf = (list: EditorOutput[]) =>
  JSON.stringify(list.map(({ name, template }) => ({ name, template })))

const removed = shallowRef<{
  index: number
  label: string
  item: EditorOutput
  toastId: string | number
  snapshot: string
} | null>(null)

function dropRemoved() {
  if (!removed.value) return
  toast.dismiss(removed.value.toastId)
  removed.value = null
}

async function addOutput() {
  dropRemoved()
  outputs.value.push({ _uid: newUid(), name: '', template: '' })
  const idx = outputs.value.length - 1
  await nextTick()
  const el = document.getElementById(`o-name-${idx}`)
  el?.closest('[data-item]')?.scrollIntoView({ block: 'nearest' })
  el?.focus({ preventScroll: true })
}

async function removeOutput(i: number) {
  dropRemoved()
  const [item] = outputs.value.splice(i, 1)
  const label = item.name.trim() ? `输出变量「${item.name.trim()}」` : '输出变量'
  const toastId = toast(`已删除${label}`, {
    action: { label: '撤销', onClick: () => void undoRemove() },
  })
  removed.value = { index: i, label, item, toastId, snapshot: snapshotOf(outputs.value) }
  await nextTick()
  document.getElementById('undo-output')?.focus()
}

async function undoRemove() {
  const r = removed.value
  if (!r) return
  dropRemoved()
  const at = Math.min(r.index, outputs.value.length)
  outputs.value.splice(at, 0, r.item)
  await nextTick()
  document.getElementById(`o-del-${at}`)?.focus()
}

watch(
  () => snapshotOf(outputs.value),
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
        <h3 class="text-sm font-semibold">输出变量</h3>
        <p class="text-muted-foreground text-xs">
          推送至目的地的环境变量，使用 Go 模板语法引用已声明的字段
        </p>
      </div>
      <span class="text-muted-foreground text-xs tabular-nums"
        >{{ outputs.length }} 个输出变量</span
      >
    </div>

    <HintText>
      字段引用格式为
      <code class="bg-muted rounded px-1 font-mono">{{ examples.ref }}</code
      >，例如
      <code class="bg-muted rounded px-1 font-mono">{{ examples.output }}</code>
    </HintText>

    <template v-for="(o, i) in outputs" :key="o._uid">
      <div
        v-if="removed && removed.index === i"
        class="flex items-center gap-3 rounded-xl border border-dashed px-4 py-2 text-sm"
      >
        <span class="text-muted-foreground mr-auto min-w-0 wrap-anywhere"
          >已删除{{ removed.label }}</span
        >
        <Button id="undo-output" variant="outline" size="sm" class="shrink-0" @click="undoRemove">
          <Undo2Icon /> 撤销
        </Button>
      </div>

      <div data-item class="grid gap-4 rounded-xl border p-4">
        <div class="flex items-center gap-2">
          <IconTile :icon="VariableIcon" size="sm" />
          <span class="min-w-0 font-mono text-sm font-medium [overflow-wrap:anywhere]">{{
            o.name || '未命名'
          }}</span>
          <Button
            :id="`o-del-${i}`"
            variant="ghost"
            size="icon-sm"
            class="ml-auto"
            aria-label="删除输出变量"
            @click="removeOutput(i)"
          >
            <Trash2Icon />
          </Button>
        </div>

        <div class="grid gap-4 sm:grid-cols-[1fr_2fr]">
          <FormField label="变量名" :for="`o-name-${i}`" :error="errors[`outputs[${i}].name`]">
            <Input
              :id="`o-name-${i}`"
              v-model="o.name"
              class="font-mono"
              placeholder="如 MY_APP_TOKEN"
            />
          </FormField>
          <FormField label="变量值" :for="`o-tpl-${i}`" :error="errors[`outputs[${i}].template`]">
            <Input :id="`o-tpl-${i}`" v-model="o.template" class="font-mono" />
            <div class="flex flex-wrap items-center gap-1">
              <span class="text-muted-foreground text-xs">插入字段</span>
              <Button
                v-for="f in fields.filter((x) => x.key)"
                :key="f.key"
                variant="outline"
                size="xs"
                class="font-mono"
                @click="insertVar(i, f.key)"
              >
                {{ f.key }}
              </Button>
              <span v-if="!fields.some((x) => x.key)" class="text-muted-foreground text-xs"
                >（暂无字段）</span
              >
            </div>
          </FormField>
        </div>

        <div
          v-if="outputResult(o.name)"
          class="flex items-start gap-2 rounded-lg border px-3 py-2 text-sm"
          :class="
            outputResult(o.name)!.ok
              ? 'border-success/25 bg-success/5'
              : 'border-border bg-muted/40'
          "
        >
          <FlaskConicalIcon class="text-muted-foreground mt-0.5 size-4 shrink-0" />
          <span v-if="outputResult(o.name)!.ok" class="font-mono break-all">{{
            outputResult(o.name)!.value
          }}</span>
          <span v-else class="text-muted-foreground">{{ outputResult(o.name)!.error }}</span>
        </div>
      </div>
    </template>

    <div
      v-if="removed && removed.index === outputs.length"
      class="flex items-center gap-3 rounded-xl border border-dashed px-4 py-2 text-sm"
    >
      <span class="text-muted-foreground mr-auto min-w-0 wrap-anywhere"
        >已删除{{ removed.label }}</span
      >
      <Button id="undo-output" variant="outline" size="sm" class="shrink-0" @click="undoRemove">
        <Undo2Icon /> 撤销
      </Button>
    </div>

    <div class="grid justify-items-start gap-1.5">
      <Button id="add-output" variant="outline" @click="addOutput">
        <PlusIcon /> 添加输出变量
      </Button>
      <p v-if="errors.outputs" class="text-destructive text-xs">{{ errors.outputs }}</p>
    </div>
  </section>
</template>
