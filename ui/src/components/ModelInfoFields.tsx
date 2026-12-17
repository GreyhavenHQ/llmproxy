// The "Limits and capabilities" part of the model forms: what an admin
// declares for clients to read. Every field can be left undeclared.

import { formatCompact, type ModelInfo } from '@/lib/api'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'

const MODALITIES = ['text', 'image', 'audio', 'video', 'pdf']
const FREEFORM = ['text', 'regex', 'lark']

// unset is "not declared": the key is left out of what is sent.
type Tri = 'unset' | 'yes' | 'no'

export interface ModelInfoForm {
  context: string
  input: string
  output: string
  tools: Tri
  temperature: Tri
  reasoning: Tri
  toggle: Tri
  effort: string
  budgetMin: string
  budgetMax: string
  // An empty list is "not declared".
  inputModalities: string[]
  outputModalities: string[]
  freeform: string[]
  family: string
  releaseDate: string
}

export const EMPTY_MODEL_INFO: ModelInfoForm = {
  context: '',
  input: '',
  output: '',
  tools: 'unset',
  temperature: 'unset',
  reasoning: 'unset',
  toggle: 'unset',
  effort: '',
  budgetMin: '',
  budgetMax: '',
  inputModalities: [],
  outputModalities: [],
  freeform: [],
  family: '',
  releaseDate: '',
}

function toTri(v: boolean | undefined): Tri {
  return v === undefined ? 'unset' : v ? 'yes' : 'no'
}

function fromTri(v: Tri): boolean | undefined {
  return v === 'unset' ? undefined : v === 'yes'
}

function numberText(v: number | undefined): string {
  return v === undefined ? '' : String(v)
}

export function toModelInfoForm(info: ModelInfo | null): ModelInfoForm {
  const caps = info?.capabilities
  const reasoning = caps?.reasoning
  return {
    context: numberText(info?.limit?.context),
    input: numberText(info?.limit?.input),
    output: numberText(info?.limit?.output),
    tools: toTri(caps?.tools),
    temperature: toTri(caps?.temperature),
    reasoning: toTri(reasoning?.supported),
    toggle: toTri(reasoning?.toggle),
    effort: (reasoning?.effort ?? []).join(', '),
    budgetMin: numberText(reasoning?.budget?.min),
    budgetMax: numberText(reasoning?.budget?.max),
    inputModalities: [...(caps?.input ?? [])],
    outputModalities: [...(caps?.output ?? [])],
    freeform: [...(caps?.freeform ?? [])],
    family: info?.family ?? '',
    releaseDate: info?.release_date ?? '',
  }
}

// Returns the object to send, null when nothing is declared, or a message
// when a field does not parse. The server does the rest of the validation.
export function fromModelInfoForm(form: ModelInfoForm): ModelInfo | null | string {
  const whole = (raw: string, label: string, min: number): number | undefined | string => {
    if (raw.trim() === '') return undefined
    const n = Number(raw)
    return Number.isInteger(n) && n >= min ? n : `${label} must be a whole number of ${min} or more`
  }
  const numbers: Record<string, number | undefined> = {}
  for (const [key, raw, label, min] of [
    ['context', form.context, 'Context window', 1],
    ['input', form.input, 'Input limit', 1],
    ['output', form.output, 'Output limit', 1],
    ['budgetMin', form.budgetMin, 'Reasoning budget min', 0],
    ['budgetMax', form.budgetMax, 'Reasoning budget max', 1],
  ] as const) {
    const n = whole(raw, label, min)
    if (typeof n === 'string') return n
    numbers[key] = n
  }

  const info: ModelInfo = {}
  const limit = { context: numbers.context, input: numbers.input, output: numbers.output }
  if (Object.values(limit).some((v) => v !== undefined)) info.limit = limit

  const caps: NonNullable<ModelInfo['capabilities']> = {
    tools: fromTri(form.tools),
    temperature: fromTri(form.temperature),
  }
  if (form.reasoning === 'no') caps.reasoning = { supported: false }
  if (form.reasoning === 'yes') {
    const effort = form.effort
      .split(',')
      .map((e) => e.trim())
      .filter((e) => e !== '')
    const budget = { min: numbers.budgetMin, max: numbers.budgetMax }
    caps.reasoning = {
      supported: true,
      toggle: fromTri(form.toggle),
      effort: effort.length > 0 ? effort : undefined,
      budget: budget.min !== undefined || budget.max !== undefined ? budget : undefined,
    }
  }
  if (form.inputModalities.length > 0) caps.input = form.inputModalities
  if (form.outputModalities.length > 0) caps.output = form.outputModalities
  if (form.freeform.length > 0) caps.freeform = form.freeform
  if (Object.values(caps).some((v) => v !== undefined)) info.capabilities = caps

  if (form.family.trim() !== '') info.family = form.family.trim()
  if (form.releaseDate.trim() !== '') info.release_date = form.releaseDate.trim()
  return Object.keys(info).length > 0 ? info : null
}

// Short labels for a list row, in a fixed order. Only declared facts appear.
export function modelInfoSummary(info: ModelInfo | null): string[] {
  if (!info) return []
  const out: string[] = []
  if (info.limit?.context !== undefined) out.push(`${formatCompact(info.limit.context)} context`)
  if (info.limit?.output !== undefined) out.push(`${formatCompact(info.limit.output)} output`)
  const caps = info.capabilities
  if (caps?.tools !== undefined) out.push(caps.tools ? 'tools' : 'no tools')
  if (caps?.reasoning) out.push(caps.reasoning.supported ? 'reasoning' : 'no reasoning')
  return out
}

function TriSelect({
  id,
  label,
  value,
  onChange,
}: {
  id: string
  label: string
  value: Tri
  onChange: (v: Tri) => void
}) {
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Select value={value} onValueChange={(v) => onChange(v as Tri)}>
        <SelectTrigger id={id} className="w-full">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectItem value="unset">Not declared</SelectItem>
          <SelectItem value="yes">Yes</SelectItem>
          <SelectItem value="no">No</SelectItem>
        </SelectContent>
      </Select>
    </div>
  )
}

function TextField({
  id,
  label,
  value,
  onChange,
  placeholder = 'not declared',
  numeric,
}: {
  id: string
  label: string
  value: string
  onChange: (v: string) => void
  placeholder?: string
  numeric?: boolean
}) {
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Input
        id={id}
        type={numeric ? 'number' : 'text'}
        min={numeric ? 0 : undefined}
        step={numeric ? 1 : undefined}
        placeholder={placeholder}
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />
    </div>
  )
}

function CheckList({
  label,
  options,
  value,
  onChange,
}: {
  label: string
  options: string[]
  value: string[]
  onChange: (v: string[]) => void
}) {
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
      <span className="w-32 text-sm font-medium">{label}</span>
      {options.map((option) => (
        <label key={option} className="flex items-center gap-2 text-sm">
          <Checkbox
            checked={value.includes(option)}
            onCheckedChange={(c) =>
              // Kept in the options' order so what is sent reads the same each time.
              onChange(options.filter((o) => (o === option ? c === true : value.includes(o))))
            }
          />
          {option}
        </label>
      ))}
      {value.length === 0 && <span className="text-xs text-muted-foreground">not declared</span>}
    </div>
  )
}

export function ModelInfoFields({
  id,
  value,
  onChange,
}: {
  id: string
  value: ModelInfoForm
  onChange: (form: ModelInfoForm) => void
}) {
  const set = (patch: Partial<ModelInfoForm>) => onChange({ ...value, ...patch })
  return (
    <fieldset className="flex flex-col gap-4 rounded-md border p-4">
      <legend className="px-1 text-sm font-medium">Limits and capabilities</legend>
      <p className="text-xs text-muted-foreground">
        Published on the model list for clients such as opencode to read. All of it is
        optional and none of it is enforced: a field left as not declared is not sent.
      </p>
      <div className="grid gap-4 sm:grid-cols-3">
        <TextField
          id={`${id}-context`}
          label="Context window (tokens)"
          value={value.context}
          onChange={(context) => set({ context })}
          numeric
        />
        <TextField
          id={`${id}-input`}
          label="Input limit (tokens)"
          value={value.input}
          onChange={(input) => set({ input })}
          numeric
        />
        <TextField
          id={`${id}-output`}
          label="Output limit (tokens)"
          value={value.output}
          onChange={(output) => set({ output })}
          numeric
        />
        <TriSelect
          id={`${id}-tools`}
          label="Tool calls"
          value={value.tools}
          onChange={(tools) => set({ tools })}
        />
        <TriSelect
          id={`${id}-temperature`}
          label="Temperature"
          value={value.temperature}
          onChange={(temperature) => set({ temperature })}
        />
        <TriSelect
          id={`${id}-reasoning`}
          label="Reasoning"
          value={value.reasoning}
          onChange={(reasoning) => set({ reasoning })}
        />
        {value.reasoning === 'yes' && (
          <>
            <TriSelect
              id={`${id}-toggle`}
              label="Reasoning can be switched off"
              value={value.toggle}
              onChange={(toggle) => set({ toggle })}
            />
            <TextField
              id={`${id}-effort`}
              label="Reasoning effort levels"
              placeholder="low, medium, high"
              value={value.effort}
              onChange={(effort) => set({ effort })}
            />
            <div className="grid grid-cols-2 gap-2">
              <TextField
                id={`${id}-budget-min`}
                label="Budget min"
                value={value.budgetMin}
                onChange={(budgetMin) => set({ budgetMin })}
                numeric
              />
              <TextField
                id={`${id}-budget-max`}
                label="Budget max"
                value={value.budgetMax}
                onChange={(budgetMax) => set({ budgetMax })}
                numeric
              />
            </div>
          </>
        )}
      </div>
      <CheckList
        label="Input modalities"
        options={MODALITIES}
        value={value.inputModalities}
        onChange={(inputModalities) => set({ inputModalities })}
      />
      <CheckList
        label="Output modalities"
        options={MODALITIES}
        value={value.outputModalities}
        onChange={(outputModalities) => set({ outputModalities })}
      />
      <CheckList
        label="Freeform tool input"
        options={FREEFORM}
        value={value.freeform}
        onChange={(freeform) => set({ freeform })}
      />
      <div className="grid gap-4 sm:grid-cols-3">
        <TextField
          id={`${id}-family`}
          label="Family"
          value={value.family}
          onChange={(family) => set({ family })}
        />
        <TextField
          id={`${id}-release-date`}
          label="Release date"
          placeholder="YYYY-MM-DD"
          value={value.releaseDate}
          onChange={(releaseDate) => set({ releaseDate })}
        />
      </div>
    </fieldset>
  )
}
