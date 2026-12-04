<script setup lang="ts">
import { ChevronDownIcon, ChevronRightIcon, EraserIcon, ImageUpIcon } from '@lucide/vue'
import { computed, ref, useTemplateRef, watch } from 'vue'

import FormField from '@/components/FormField.vue'
import SourceAvatar from '@/components/SourceAvatar.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Textarea } from '@/components/ui/textarea'
import { secondaryKey } from '@/format'
import type { SourceDoc } from '@/types'

const doc = defineModel<SourceDoc>({ required: true })

const props = defineProps<{
  isNew: boolean
  errors: Record<string, string>
}>()

const iconTypes = ['image/png', 'image/jpeg', 'image/webp', 'image/svg+xml']
const maxIconBytes = 64 * 1024
const iconInput = useTemplateRef<HTMLInputElement>('iconInput')
const iconError = ref('')

const advancedOpen = ref(false)
const hasAdvancedError = computed(() => !!(props.errors.merge_window || props.errors.min_interval))

watch(
  hasAdvancedError,
  (has) => {
    if (has) advancedOpen.value = true
  },
  { immediate: true },
)

function pickIcon() {
  iconInput.value?.click()
}

function readIcon(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  if (!iconTypes.includes(file.type)) {
    iconError.value = '仅支持 PNG、JPEG、WebP 或 SVG 图片'
    return
  }
  if (file.size > maxIconBytes) {
    iconError.value = `图片为 ${Math.ceil(file.size / 1024)} KB，超过 64 KB 上限，请压缩后重试`
    return
  }
  const reader = new FileReader()
  reader.onload = () => {
    doc.value.icon = String(reader.result)
    iconError.value = ''
  }
  reader.onerror = () => {
    iconError.value = '读取图片失败'
  }
  reader.readAsDataURL(file)
}

function expandAdvanced() {
  advancedOpen.value = true
}

defineExpose({ expandAdvanced })
</script>

<template>
  <section class="grid gap-4">
    <div class="border-b pb-2">
      <h3 class="text-sm font-semibold">基本信息</h3>
    </div>
    <div class="grid gap-4 sm:grid-cols-2">
      <FormField
        label="来源标识"
        for="src-key"
        :error="errors.key"
        :hint="
          isNew
            ? '以小写字母开头，可包含小写字母、数字、- 和 _；用于变量备注 ferry:<标识>；创建后不可修改'
            : '创建后不可修改'
        "
      >
        <Input
          id="src-key"
          v-model="doc.key"
          :disabled="!isNew"
          class="font-mono"
          placeholder="如 my_app"
        />
      </FormField>
      <FormField label="名称" for="src-name" :error="errors.name">
        <Input id="src-name" v-model="doc.name" placeholder="显示名称" />
      </FormField>
      <FormField
        label="图标"
        for="src-icon"
        optional
        full
        :error="iconError || errors.icon"
        hint="PNG、JPEG、WebP 或 SVG，不超过 64 KB；未设置时显示名称首字"
      >
        <div class="flex items-center gap-3">
          <SourceAvatar
            :name="doc.name || doc.key || '?'"
            :skey="doc.key"
            :icon="doc.icon ?? ''"
            size="lg"
          />
          <Button id="src-icon" type="button" variant="outline" @click="pickIcon">
            <ImageUpIcon /> {{ doc.icon ? '更换图片' : '选择图片' }}
          </Button>
          <Button
            v-if="doc.icon"
            type="button"
            variant="ghost"
            @click="((doc.icon = ''), (iconError = ''))"
          >
            <EraserIcon /> 清除
          </Button>
          <input
            ref="iconInput"
            type="file"
            accept="image/png,image/jpeg,image/webp,image/svg+xml"
            class="hidden"
            tabindex="-1"
            aria-hidden="true"
            @change="readIcon"
          />
        </div>
      </FormField>
      <FormField label="说明" for="src-desc" optional full :error="errors.description">
        <Textarea
          id="src-desc"
          v-model="doc.description"
          rows="3"
          placeholder="触发更新的页面或操作"
        />
      </FormField>
    </div>
  </section>

  <section class="grid gap-4">
    <div class="border-b pb-2">
      <h3 class="text-sm font-semibold">通知与生效</h3>
      <p class="text-muted-foreground text-xs">客户端通知策略与回传生效方式</p>
    </div>
    <div class="grid gap-4 sm:grid-cols-2">
      <FormField label="设备通知" for="src-notify" :error="errors.notify">
        <NativeSelect id="src-notify" v-model="doc.notify" class="w-full">
          <NativeSelectOption value="always">每次回传</NativeSelectOption>
          <NativeSelectOption value="changed">值变化时</NativeSelectOption>
          <NativeSelectOption value="first">仅首次</NativeSelectOption>
        </NativeSelect>
      </FormField>
      <FormField
        label="生效方式"
        for="src-review"
        :error="errors.review"
        hint="校验失败的值自动驳回"
      >
        <NativeSelect id="src-review" v-model="doc.review" class="w-full">
          <NativeSelectOption value="auto">校验通过后自动生效</NativeSelectOption>
          <NativeSelectOption value="manual">人工审核后生效</NativeSelectOption>
        </NativeSelect>
      </FormField>
      <FormField
        label="身份字段"
        for="src-identity"
        :error="errors.identity_field"
        full
        hint="用于区分多个身份（如多账号）；也可在「匹配与字段」的字段卡片上直接指定"
      >
        <NativeSelect id="src-identity" v-model="doc.identity_field" class="w-full">
          <NativeSelectOption value="">无（单一身份）</NativeSelectOption>
          <NativeSelectOption
            v-for="f in doc.fields.filter((x) => x.key)"
            :key="f.key"
            :value="f.key"
          >
            {{ f.name || f.key }}{{ secondaryKey(f.name, f.key) ? `（${f.key}）` : '' }}
          </NativeSelectOption>
        </NativeSelect>
      </FormField>
    </div>
  </section>

  <section class="rounded-xl border">
    <button
      type="button"
      class="focus-visible:ring-ring/50 flex w-full items-center gap-2 rounded-xl px-4 py-3 text-left text-sm outline-none focus-visible:ring-3"
      :aria-expanded="advancedOpen"
      @click="advancedOpen = !advancedOpen"
    >
      <ChevronDownIcon v-if="advancedOpen" class="text-muted-foreground size-4 shrink-0" />
      <ChevronRightIcon v-else class="text-muted-foreground size-4 shrink-0" />
      <span class="font-semibold">高级选项</span>
      <span v-if="!advancedOpen" class="text-muted-foreground ml-auto text-xs tabular-nums">
        合并窗口 {{ doc.merge_window ?? 60 }} 秒 · 最短回传间隔 {{ doc.min_interval ?? 60 }} 秒
      </span>
    </button>
    <div v-if="advancedOpen" class="grid gap-4 border-t p-4 sm:grid-cols-2">
      <FormField
        label="合并窗口（秒）"
        for="src-merge"
        :error="errors.merge_window"
        hint="自首次回传起计时，窗口内的回传合并为一批；字段齐全时提前处理；0 表示立即处理"
      >
        <Input id="src-merge" v-model.number="doc.merge_window" type="number" min="0" max="3600" />
      </FormField>
      <FormField
        label="最短回传间隔（秒）"
        for="src-interval"
        :error="errors.min_interval"
        hint="间隔内相同值不重复回传"
      >
        <Input
          id="src-interval"
          v-model.number="doc.min_interval"
          type="number"
          min="0"
          max="86400"
        />
      </FormField>
    </div>
  </section>
</template>
