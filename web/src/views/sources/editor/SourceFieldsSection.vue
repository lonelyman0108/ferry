<script setup lang="ts">
import {
  ChevronDownIcon,
  ChevronRightIcon,
  CircleAlertIcon,
  CircleCheckIcon,
  CircleXIcon,
  FlaskConicalIcon,
  KeyRoundIcon,
  LockIcon,
  PlusIcon,
  Trash2Icon,
  TriangleAlertIcon,
  Undo2Icon,
  UserCheckIcon,
} from '@lucide/vue'
import { nextTick, onBeforeUnmount, reactive, shallowRef, watch } from 'vue'
import { toast } from 'vue-sonner'

import FormField from '@/components/FormField.vue'
import IconTile from '@/components/IconTile.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Switch } from '@/components/ui/switch'
import { fmtTime, secondaryKey } from '@/format'
import type { Tone } from '@/lib/tone'
import type { FieldDoc, MatcherDoc, TryValue } from '@/types'

export interface EditorField extends FieldDoc {
  _uid: string
}

const fields = defineModel<EditorField[]>({ required: true })
const identityField = defineModel<string>('identityField', { default: '' })

const props = defineProps<{
  matchers: MatcherDoc[]
  errors: Record<string, string>
  fieldResults: Record<string, TryValue>
}>()

const inOptions = [
  {
    value: 'header',
    label: '请求头',
    hint: '请求头名称，不区分大小写',
    placeholder: 'Authorization',
  },
  { value: 'cookie', label: 'Cookie', hint: 'Cookie 名称', placeholder: 'session_id' },
  { value: 'query', label: 'URL 参数', hint: 'URL 中 ? 之后的参数名', placeholder: 'token' },
  {
    value: 'body_json',
    label: 'JSON 正文',
    hint: '以点号分隔层级，数组使用下标，如 data.token、list.0.id',
    placeholder: 'data.token',
  },
  { value: 'body_form', label: '表单正文', hint: '表单字段名', placeholder: 'token' },
  {
    value: 'regex',
    label: '正则',
    hint: '读取第一个捕获组（括号）中的内容',
    placeholder: 'token=([^&]+)',
  },
]

const typeOptions: { value: string; label: string; short: string; tone: Tone }[] = [
  { value: 'text', label: '文本', short: '文本', tone: 'neutral' },
  { value: 'jwt', label: 'JWT（自动识别过期时间）', short: 'JWT', tone: 'violet' },
  { value: 'cookie', label: 'Cookie', short: 'Cookie', tone: 'amber' },
  { value: 'json', label: 'JSON', short: 'JSON', tone: 'sky' },
  { value: 'number', label: '数字', short: '数字', tone: 'indigo' },
  { value: 'bool', label: '布尔', short: '布尔', tone: 'emerald' },
]

const inOf = (f: FieldDoc) => inOptions.find((o) => o.value === f.in) ?? inOptions[0]
const typeOf = (f: FieldDoc) => typeOptions.find((o) => o.value === f.type) ?? typeOptions[0]

const matcherLabel = (name: string) => {
  const m = props.matchers.find((x) => x.name === name)
  return m ? `${m.name} · ${m.host || '未填域名'}${m.path ? ' ' + m.path : ''}` : name
}

const expanded = reactive<Record<string, boolean>>({})
const isExpanded = (uid: string) => !!expanded[uid]
const toggleExpanded = (uid: string) => {
  expanded[uid] = !expanded[uid]
}
function expandIndex(index: number) {
  const item = fields.value[index]
  if (item) expanded[item._uid] = true
}

const fieldHasError = (i: number) =>
  Object.keys(props.errors).some((k) => k.startsWith(`fields[${i}].`))
const fieldResult = (f: FieldDoc): TryValue | undefined => {
  const key = f.key.trim()
  return key ? props.fieldResults[key] : undefined
}
const isIdentity = (f: FieldDoc) => !!f.key.trim() && identityField.value === f.key.trim()

function toggleIdentity(f: FieldDoc) {
  const key = f.key.trim()
  if (!key) return
  identityField.value = identityField.value === key ? '' : key
}

function onKeyChange(f: EditorField, nextVal: string | number) {
  const prevKey = f.key.trim()
  const nextStr = String(nextVal)
  const wasIdentity = !!prevKey && identityField.value === prevKey
  f.key = nextStr
  if (wasIdentity) identityField.value = nextStr.trim()
}

let localUid = 0
const newUid = () => `f-new-${++localUid}`
const snapshotOf = (list: EditorField[]) => JSON.stringify(list)

const removed = shallowRef<{
  index: number
  label: string
  item: EditorField
  wasIdentity: string
  toastId: string | number
  snapshot: string
} | null>(null)

function dropRemoved() {
  if (!removed.value) return
  toast.dismiss(removed.value.toastId)
  removed.value = null
}

async function addField() {
  dropRemoved()
  const item: EditorField = {
    _uid: newUid(),
    key: '',
    name: '',
    matcher: '',
    in: 'header',
    path: '',
    regex_on: '',
    type: 'text',
    sensitive: false,
    min_len: undefined,
    max_len: undefined,
    pattern: '',
  }
  fields.value.push(item)
  expanded[item._uid] = true
  const idx = fields.value.length - 1
  await nextTick()
  const el = document.getElementById(`f-key-${idx}`)
  el?.closest('[data-item]')?.scrollIntoView({ block: 'nearest' })
  el?.focus({ preventScroll: true })
}

async function removeField(i: number) {
  dropRemoved()
  const [item] = fields.value.splice(i, 1)
  const wasIdentity = item.key && item.key === identityField.value ? item.key : ''
  if (wasIdentity) identityField.value = ''
  const label = item.key.trim() ? `字段「${item.key.trim()}」` : '字段'
  const toastId = toast(`已删除${label}`, {
    action: { label: '撤销', onClick: () => void undoRemove() },
  })
  removed.value = {
    index: i,
    label,
    item,
    wasIdentity,
    toastId,
    snapshot: snapshotOf(fields.value),
  }
  await nextTick()
  document.getElementById('undo-field')?.focus()
}

async function undoRemove() {
  const r = removed.value
  if (!r) return
  dropRemoved()
  const at = Math.min(r.index, fields.value.length)
  fields.value.splice(at, 0, r.item)
  if (r.wasIdentity && !identityField.value) identityField.value = r.wasIdentity
  await nextTick()
  document.getElementById(`f-del-${at}`)?.focus()
}

watch(
  () => snapshotOf(fields.value),
  (s) => {
    if (s !== removed.value?.snapshot) dropRemoved()
  },
)
onBeforeUnmount(dropRemoved)

defineExpose({ expandIndex })
</script>

<template>
  <section class="grid gap-4">
    <div class="flex flex-wrap items-center justify-between gap-2 border-b pb-2">
      <div class="grid gap-0.5">
        <h3 class="text-sm font-semibold">读取字段</h3>
        <p class="text-muted-foreground text-xs">
          客户端仅回传已声明的字段；服务端按相同规则复核。点击卡片展开或收起详细配置
        </p>
      </div>
      <span class="text-muted-foreground text-xs tabular-nums">{{ fields.length }} 个字段</span>
    </div>

    <template v-for="(f, i) in fields" :key="f._uid">
      <div
        v-if="removed && removed.index === i"
        class="flex items-center gap-3 rounded-xl border border-dashed px-4 py-2 text-sm"
      >
        <span class="text-muted-foreground mr-auto min-w-0 wrap-anywhere"
          >已删除{{ removed.label }}</span
        >
        <Button id="undo-field" variant="outline" size="sm" class="shrink-0" @click="undoRemove">
          <Undo2Icon /> 撤销
        </Button>
      </div>

      <div
        data-item
        class="grid rounded-xl border transition-colors"
        :class="fieldHasError(i) ? 'border-destructive/50' : ''"
      >
        <div class="flex items-center gap-2 p-3">
          <button
            type="button"
            class="focus-visible:ring-ring/50 flex min-w-0 flex-1 items-center gap-2 rounded-md py-0.5 text-left outline-none focus-visible:ring-3"
            :aria-expanded="isExpanded(f._uid)"
            @click="toggleExpanded(f._uid)"
          >
            <ChevronDownIcon
              v-if="isExpanded(f._uid)"
              class="text-muted-foreground size-4 shrink-0"
            />
            <ChevronRightIcon v-else class="text-muted-foreground size-4 shrink-0" />
            <IconTile :icon="KeyRoundIcon" size="sm" class="max-sm:hidden" />
            <div class="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1 text-sm">
              <span class="truncate font-medium">{{ f.name || f.key || '未命名字段' }}</span>
              <span
                v-if="secondaryKey(f.name, f.key)"
                class="text-muted-foreground truncate font-mono text-xs"
                >· {{ f.key }}</span
              >
              <span class="text-muted-foreground truncate font-mono text-xs">
                · {{ inOf(f).label }}:{{ f.path || '未填路径' }}
              </span>
              <StatusBadge :tone="typeOf(f).tone">{{ typeOf(f).short }}</StatusBadge>
              <StatusBadge v-if="f.sensitive" tone="warning" :icon="LockIcon">敏感</StatusBadge>
              <template v-if="fieldResult(f)">
                <StatusBadge
                  v-if="fieldResult(f)!.ok && !fieldResult(f)!.invalid"
                  tone="success"
                  :icon="CircleCheckIcon"
                  >已读取</StatusBadge
                >
                <StatusBadge v-else-if="fieldResult(f)!.ok" tone="warning" :icon="TriangleAlertIcon"
                  >校验未通过</StatusBadge
                >
                <StatusBadge v-else tone="neutral" :icon="CircleXIcon">未读取</StatusBadge>
              </template>
              <StatusBadge v-if="fieldHasError(i)" tone="danger" :icon="CircleAlertIcon"
                >有误</StatusBadge
              >
            </div>
          </button>

          <div class="flex shrink-0 items-center gap-1">
            <Button
              type="button"
              role="radio"
              :aria-checked="isIdentity(f)"
              :variant="isIdentity(f) ? 'secondary' : 'outline'"
              size="xs"
              :disabled="!f.key.trim()"
              :class="isIdentity(f) ? 'border-primary/40 bg-primary/10 text-primary border' : ''"
              :title="
                !f.key.trim()
                  ? '填写字段标识后可设为身份标识'
                  : isIdentity(f)
                    ? '当前用于区分多账号身份，点击取消'
                    : '设为区分多账号的身份标识字段'
              "
              @click="toggleIdentity(f)"
            >
              <UserCheckIcon class="size-3.5" />
              <span class="max-sm:hidden">{{ isIdentity(f) ? '身份标识' : '设为身份标识' }}</span>
            </Button>
            <Button
              :id="`f-del-${i}`"
              variant="ghost"
              size="icon-sm"
              aria-label="删除字段"
              @click="removeField(i)"
            >
              <Trash2Icon />
            </Button>
          </div>
        </div>

        <div v-if="isExpanded(f._uid)" class="grid gap-4 border-t p-4">
          <div class="grid gap-4 sm:grid-cols-2">
            <FormField
              label="字段标识"
              :for="`f-key-${i}`"
              :error="errors[`fields[${i}].key`]"
              hint="以小写字母开头，可包含小写字母、数字和 _；作为输出变量中的引用名"
            >
              <Input
                :id="`f-key-${i}`"
                :model-value="f.key"
                class="font-mono"
                placeholder="如 token"
                @update:model-value="(v) => onKeyChange(f, v)"
              />
            </FormField>
            <FormField
              label="名称"
              :for="`f-name-${i}`"
              :error="errors[`fields[${i}].name`]"
              optional
            >
              <Input :id="`f-name-${i}`" v-model="f.name" placeholder="如 登录令牌" />
            </FormField>
            <FormField
              label="匹配规则"
              :for="`f-matcher-${i}`"
              :error="errors[`fields[${i}].matcher`]"
              full
              hint="仅从命中该匹配规则的请求中读取"
            >
              <NativeSelect :id="`f-matcher-${i}`" v-model="f.matcher" class="w-full">
                <NativeSelectOption value="">任一匹配规则</NativeSelectOption>
                <NativeSelectOption
                  v-for="m in matchers.filter((x) => x.name)"
                  :key="m.name"
                  :value="m.name"
                  >{{ matcherLabel(m.name) }}</NativeSelectOption
                >
              </NativeSelect>
            </FormField>
            <FormField label="读取位置" :for="`f-in-${i}`" :error="errors[`fields[${i}].in`]">
              <NativeSelect :id="`f-in-${i}`" v-model="f.in" class="w-full">
                <NativeSelectOption v-for="o in inOptions" :key="o.value" :value="o.value">{{
                  o.label
                }}</NativeSelectOption>
              </NativeSelect>
            </FormField>
            <FormField
              :label="f.in === 'regex' ? '正则表达式' : '键名 / 路径'"
              :for="`f-path-${i}`"
              :error="errors[`fields[${i}].path`]"
              :hint="inOf(f).hint"
            >
              <Input
                :id="`f-path-${i}`"
                v-model="f.path"
                class="font-mono"
                :placeholder="inOf(f).placeholder"
              />
            </FormField>
            <FormField
              v-if="f.in === 'regex'"
              label="匹配对象"
              :for="`f-regex-on-${i}`"
              :error="errors[`fields[${i}].regex_on`]"
            >
              <NativeSelect :id="`f-regex-on-${i}`" v-model="f.regex_on" class="w-full">
                <NativeSelectOption value="url">完整 URL</NativeSelectOption>
                <NativeSelectOption value="body">请求正文</NativeSelectOption>
              </NativeSelect>
            </FormField>
          </div>

          <div class="grid gap-4 border-t pt-4 sm:grid-cols-2">
            <FormField
              label="类型"
              :for="`f-type-${i}`"
              :error="errors[`fields[${i}].type`]"
              :hint="
                f.type === 'jwt'
                  ? '解析 exp：到期前提醒，已过期的值自动驳回'
                  : '类型不符的值自动驳回'
              "
            >
              <NativeSelect :id="`f-type-${i}`" v-model="f.type" class="w-full">
                <NativeSelectOption v-for="o in typeOptions" :key="o.value" :value="o.value">{{
                  o.label
                }}</NativeSelectOption>
              </NativeSelect>
            </FormField>
            <div class="grid grid-cols-2 gap-3">
              <FormField
                label="最小长度"
                :for="`f-min-${i}`"
                :error="errors[`fields[${i}].min_len`]"
                optional
              >
                <Input
                  :id="`f-min-${i}`"
                  v-model.number="f.min_len"
                  type="number"
                  min="0"
                  placeholder="不限"
                />
              </FormField>
              <FormField
                label="最大长度"
                :for="`f-max-${i}`"
                :error="errors[`fields[${i}].max_len`]"
                optional
              >
                <Input
                  :id="`f-max-${i}`"
                  v-model.number="f.max_len"
                  type="number"
                  min="0"
                  placeholder="不限"
                />
              </FormField>
            </div>
            <FormField
              label="校验正则"
              :for="`f-pattern-${i}`"
              :error="errors[`fields[${i}].pattern`]"
              optional
              full
              hint="不匹配的值自动驳回"
            >
              <Input
                :id="`f-pattern-${i}`"
                v-model="f.pattern"
                class="font-mono"
                placeholder="如 ^[A-Za-z0-9._-]+$"
              />
            </FormField>
            <FormField full hint="加密存储；界面中脱敏显示，查看原值记入审计；通知中不含字段值">
              <Label class="font-normal"><Switch v-model="f.sensitive" /> 敏感字段</Label>
            </FormField>
          </div>

          <div
            v-if="fieldResult(f)"
            class="flex items-start gap-2 rounded-lg border px-3 py-2 text-sm"
            :class="
              fieldResult(f)!.ok && !fieldResult(f)!.invalid
                ? 'border-success/25 bg-success/5'
                : fieldResult(f)!.ok
                  ? 'border-warning/30 bg-warning/5'
                  : 'border-border bg-muted/40'
            "
          >
            <FlaskConicalIcon class="text-muted-foreground mt-0.5 size-4 shrink-0" />
            <div class="grid min-w-0 gap-0.5">
              <template v-if="fieldResult(f)!.ok">
                <span class="font-mono break-all">{{ fieldResult(f)!.value }}</span>
                <span v-if="fieldResult(f)!.invalid" class="text-warning text-xs"
                  >校验未通过：{{ fieldResult(f)!.invalid }}</span
                >
                <span v-else-if="fieldResult(f)!.expires_at" class="text-muted-foreground text-xs"
                  >过期时间 {{ fmtTime(fieldResult(f)!.expires_at!) }}</span
                >
              </template>
              <span v-else class="text-muted-foreground">{{ fieldResult(f)!.error }}</span>
            </div>
          </div>
        </div>
      </div>
    </template>

    <div
      v-if="removed && removed.index === fields.length"
      class="flex items-center gap-3 rounded-xl border border-dashed px-4 py-2 text-sm"
    >
      <span class="text-muted-foreground mr-auto min-w-0 wrap-anywhere"
        >已删除{{ removed.label }}</span
      >
      <Button id="undo-field" variant="outline" size="sm" class="shrink-0" @click="undoRemove">
        <Undo2Icon /> 撤销
      </Button>
    </div>

    <div class="grid justify-items-start gap-1.5">
      <Button id="add-field" variant="outline" @click="addField"> <PlusIcon /> 添加字段 </Button>
      <p v-if="errors.fields" class="text-destructive text-xs">{{ errors.fields }}</p>
    </div>
  </section>
</template>
