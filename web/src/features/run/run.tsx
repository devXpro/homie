import { ActionSheet, Button, currentLang, isApiError, ProgressBar, seg, Sheet, SheetFooter, Spinner, SuccessCheck, toast, useNow } from '@devxpro/mcp-gatekeeper-ui'
import { useQueryClient, type QueryClient } from '@tanstack/react-query'
import { TriangleAlert } from 'lucide-react'
import { useCallback, useEffect, useId, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { useLocation } from 'react-router'
import { homeApi, invalidFields, isInvalid, pointedAt } from '@/lib/api'
import { errorText } from '@/lib/errors'
import { callBus, useEventsConnected } from '@/lib/events'
import { fmtClock } from '@/lib/format'
import { hq, useCall, useInventory, usePlugin } from '@/lib/queries'
import { questionMessage, questionTool } from '@/lib/question'
import { buildFields, initialValues, serverErrors, validate, type FieldErrors, type FormValues } from '@/lib/schema'
import { fieldCount, groupTools, isDestructive, progressMessage, toolDescription, toolTitle } from '@/lib/tools'
import type { Call, CallInput, List, PluginDetail, Tool } from '@/lib/types'
import { ResultView, type FollowUpContext } from './ResultView'
import { SchemaForm } from './SchemaForm'

// The run sheet: an admin tool as a form, then the call with its progress and the questions the tool asks on the
// way, then the result with follow-up actions. Calls are detached from the page: closing the sheet never cancels; the
// running-action pill reopens it, and a toast says when a call asks a question or ends while its sheet is closed.

export interface RunRequest {
  tool: Tool
  prefill?: FormValues
  /** the device sheet fills the target and hides it */
  hideTarget?: boolean
  /** attach to a call that already runs (the pill, a reload, 409 call_running) */
  callId?: string
}

/** Calls started from a run sheet; only they get the "done" toast. */
const myCalls = new Set<string>()
/** The last question of each of myCalls the sheet has seen, by call id: a question gets one toast at most. */
const seenQuestion = new Map<string, string>()

function toolFromCache(qc: QueryClient, pluginId: string, name: string) {
  return qc.getQueryData<PluginDetail>(hq.plugin(pluginId))?.tools.find((t) => t.name === name)
}

// The one run sheet of the admin, kept outside React: pages open it (useRun), and the shell's overlay shows it on
// every page (RunSheet), so a call's sheet survives navigation.
interface RunSheetState {
  req: RunRequest
  key: number
  /** the page it was opened on: the sheet belongs there; navigating away closes it (the call keeps running) */
  path: string
  open: boolean
  /** the call the sheet shows, once it runs */
  callId?: string
}

let sheet: RunSheetState | null = null
let seq = 0
const listeners = new Set<() => void>()

function setSheet(next: RunSheetState | null) {
  sheet = next
  for (const l of listeners) l()
}

function subscribe(l: () => void) {
  listeners.add(l)
  return () => {
    listeners.delete(l)
  }
}

const getSheet = () => sheet

/** openRun shows a tool's run sheet on the current page: its form, or the call it attaches to. */
function openRun(req: RunRequest) {
  setSheet({ req, key: ++seq, path: window.location.pathname, open: true, callId: req.callId })
}

function closeRun() {
  if (sheet) setSheet({ ...sheet, open: false })
}

function showCall(key: number, callId: string | undefined) {
  if (sheet?.key === key) setSheet({ ...sheet, callId })
}

/** openCall reopens a running call's sheet, finding its tool in the cache or asking homed. */
function openCall(qc: QueryClient, call: Pick<Call, 'id' | 'tool' | 'pluginId' | 'title' | 'timeoutMs'>) {
  const show = (tool: Tool) => openRun({ tool, callId: call.id })
  const cached = toolFromCache(qc, call.pluginId, call.tool)
  if (cached) return show(cached)
  void qc
    .fetchQuery({ queryKey: hq.plugin(call.pluginId), queryFn: () => homeApi.get<PluginDetail>(`/plugins/${seg(call.pluginId)}`) })
    .then((d) => d.tools.find((x) => x.name === call.tool))
    .catch(() => undefined)
    .then((tool) =>
      show(
        tool ?? {
          name: call.tool,
          pluginId: call.pluginId,
          title: call.title,
          description: '',
          audience: 'admin',
          inputSchema: { type: 'object', properties: {} },
          timeoutMs: call.timeoutMs,
          inventory: false,
        },
      ),
    )
}

/** useOpenRunSheet is the run sheet open on this page, if any. */
function useOpenRunSheet(): RunSheetState | undefined {
  const s = useSyncExternalStore(subscribe, getSheet, getSheet)
  const { pathname } = useLocation()
  return s?.open && s.path === pathname ? s : undefined
}

/** useRun: open a tool's sheet or a running call's; the call the open sheet shows, so the pill can leave it out. */
export function useRun() {
  const qc = useQueryClient()
  const shownCallId = useOpenRunSheet()?.callId
  return useMemo(() => ({ openRun, openCall: (call: Parameters<typeof openCall>[1]) => openCall(qc, call), shownCallId }), [qc, shownCallId])
}

/** RunSheet is the run sheet itself, mounted once by the shell's overlay; a call that ends unseen gets a toast. */
export function RunSheet() {
  const qc = useQueryClient()
  const { t } = useTranslation()
  const lang = currentLang()
  const shown = useOpenRunSheet()
  const s = useSyncExternalStore(subscribe, getSheet, getSheet)
  const shownCall = useRef<string | undefined>(undefined)
  useEffect(() => {
    shownCall.current = shown?.callId
  }, [shown])

  // A call that asks a question or ends while its sheet is closed gets a toast.
  useEffect(
    () =>
      callBus.on((c) => {
        if (!myCalls.has(c.id)) return
        const title = () => {
          const tool = toolFromCache(qc, c.pluginId, c.tool)
          return tool ? toolTitle(tool, currentLang()) : c.title
        }
        if (c.state === 'running') {
          if (c.input && seenQuestion.get(c.id) !== c.input.id) {
            seenQuestion.set(c.id, c.input.id)
            if (shownCall.current !== c.id) toast(t('run.question_bg', { title: title() }), 'info')
          }
          return
        }
        myCalls.delete(c.id)
        seenQuestion.delete(c.id)
        if (shownCall.current === c.id) return
        if (c.state === 'ok') toast(t('run.done_bg', { title: title() }), 'success')
        else if (c.state !== 'cancelled') toast(t('run.failed_bg', { title: title() }), 'warning')
      }),
    [qc, t],
  )

  const key = s?.key
  const onCallShown = useCallback(
    (id: string | undefined) => {
      if (key !== undefined) showCall(key, id)
    },
    [key],
  )

  return (
    <Sheet open={!!shown} onClose={closeRun} title={s ? toolTitle(s.req.tool, lang) : ''}>
      {s && <RunContent key={s.key} req={s.req} onClose={closeRun} onCallShown={onCallShown} onFollowUp={openRun} />}
    </Sheet>
  )
}

function RunContent({
  req,
  onClose,
  onCallShown,
  onFollowUp,
}: {
  req: RunRequest
  onClose: () => void
  onCallShown: (id: string | undefined) => void
  onFollowUp: (r: RunRequest) => void
}) {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const lang = currentLang()
  const tool = req.tool
  const fields = useMemo(() => buildFields(tool, lang, { hideTarget: req.hideTarget }), [tool, lang, req.hideTarget])
  const [values, setValues] = useState<FormValues>(() => initialValues(fields, req.prefill))
  const [errors, setErrors] = useState<FieldErrors>({})
  const [otherErrors, setOtherErrors] = useState<string[]>([])
  const [callId, setCallId] = useState<string | undefined>(req.callId)
  const [submitError, setSubmitError] = useState<unknown>(null)
  const [submitting, setSubmitting] = useState(false)
  // A tool with no fields runs as soon as it opens; a destructive one asks first.
  const noFields = fieldCount(tool, req.hideTarget) === 0
  const [confirming, setConfirming] = useState(() => noFields && isDestructive(tool) && !req.callId)
  const autoRan = useRef(false)
  const sse = useEventsConnected()
  const call = useCall(callId)
  const c = call.data
  // While the event stream is down, poll the running call instead.
  useEffect(() => {
    if (!callId || sse || c?.state !== 'running') return
    const id = setInterval(() => void qc.invalidateQueries({ queryKey: hq.call(callId) }), 1500)
    return () => clearInterval(id)
  }, [callId, sse, c?.state, qc])

  const plugin = usePlugin(tool.pluginId)
  const groups = useMemo(() => groupTools(plugin.data?.tools ?? [], lang), [plugin.data, lang])
  const hasInventory = !!plugin.data?.inventoryTool
  const inventory = useInventory(tool.pluginId, hasInventory)
  const needsInventory = fields.some((f) => f.kind === 'target')

  const start = useCallback(
    async (args: Record<string, unknown>) => {
      setSubmitting(true)
      setSubmitError(null)
      setOtherErrors([])
      try {
        const created = await homeApi.post<Call>(`/tools/${seg(tool.name)}/calls`, { args })
        // An event may have come first with a newer state of the call (progress, a question): that one stays.
        qc.setQueryData<Call>(hq.call(created.id), (old) => old ?? created)
        myCalls.add(created.id)
        setCallId(created.id)
        onCallShown(created.id)
      } catch (err) {
        // The same tool runs already: attach to that call (409 names it; else find it among the running ones).
        const running = isApiError(err, 'call_running') ? (pointedAt(err, 'callId') ?? (await runningCallOf(tool.name))) : undefined
        if (running) {
          myCalls.add(running)
          setCallId(running)
          onCallShown(running)
        } else if (isInvalid(err)) {
          const mapped = serverErrors(tool, fields, invalidFields(err), t)
          setErrors(mapped.errors)
          setOtherErrors(mapped.other.length ? mapped.other : Object.keys(mapped.errors).length ? [] : [errorText(err, t)])
        } else {
          setSubmitError(err)
        }
      } finally {
        setSubmitting(false)
      }
    },
    [tool, fields, qc, t, onCallShown],
  )

  const submit = (confirmed = false) => {
    const v = validate(tool, fields, values, t)
    setErrors(v.errors)
    if (Object.keys(v.errors).length > 0) {
      requestAnimationFrame(() => document.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus())
      return
    }
    if (isDestructive(tool) && !confirmed) {
      setConfirming(true)
      return
    }
    void start(v.args)
  }

  useEffect(() => {
    if (autoRan.current || callId || !noFields || isDestructive(tool)) return
    autoRan.current = true
    void start(buildArgsForEmpty(values))
  }, [noFields, callId, tool, start, values])

  const retry = () => {
    setCallId(undefined)
    onCallShown(undefined)
    setSubmitError(null)
    if (noFields) {
      autoRan.current = false
      if (isDestructive(tool)) setConfirming(true)
    }
  }

  const ctx: FollowUpContext = {
    moduleActions: groups.moduleActions,
    itemActions: groups.itemActions,
    inventory: inventory.data?.items ?? [],
    self: tool.name,
    onAction: (next, prefill) => onFollowUp({ tool: next, prefill }),
  }

  const description = toolDescription(tool, lang)
  let body: ReactNode
  let footer: ReactNode

  if (!callId && submitError) {
    body = <Outcome icon="warning" title={t('run.failed')} text={errorText(submitError, t)} />
    footer = (
      <>
        <Button variant="filled" size="lg" onClick={retry}>
          {t('common.retry')}
        </Button>
        <Button variant="plain" size="lg" onClick={onClose}>
          {t('common.close')}
        </Button>
      </>
    )
  } else if (!callId) {
    body = (
      <form
        id="run-form"
        noValidate
        onSubmit={(e) => {
          e.preventDefault()
          submit()
        }}
      >
        {description && <p className="mb-5 type-subheadline text-label-2">{description}</p>}
        {noFields ? (
          !isDestructive(tool) && (
            <div className="flex justify-center py-8">
              <Spinner size="lg" />
            </div>
          )
        ) : (
          <SchemaForm
            fields={fields}
            values={values}
            errors={errors}
            onChange={(v) => setValues(v)}
            onBlur={(pointer) => {
              const v = validate(tool, fields, values, t)
              setErrors((old) => {
                const rest = Object.fromEntries(Object.entries(old).filter(([k]) => k !== pointer))
                return v.errors[pointer] ? { ...rest, [pointer]: v.errors[pointer] } : rest
              })
            }}
            inventory={needsInventory ? inventory.data?.items : undefined}
          />
        )}
        {otherErrors.length > 0 && (
          <p role="alert" className="mt-4 type-footnote text-danger-text">
            {otherErrors.join(' ')}
          </p>
        )}
      </form>
    )
    footer = !noFields && (
      <Button
        type="submit"
        form="run-form"
        variant={isDestructive(tool) ? 'destructive-filled' : 'filled'}
        size="lg"
        loading={submitting}
      >
        {toolTitle(tool, lang)}
      </Button>
    )
  } else if (c?.state === 'running' && c.input) {
    // The tool asks the person something on the way; a new question (a new id) starts with a fresh form.
    body = <Question key={c.input.id} call={c} input={c.input} />
  } else if (!c || c.state === 'running') {
    body = <Running call={c} tool={tool} />
    footer = (
      <Button
        variant="plain"
        size="lg"
        disabled={!c}
        onClick={() => {
          if (!c) return
          void homeApi.del<Call>(`/calls/${seg(c.id)}`).then((x) => x && qc.setQueryData(hq.call(x.id), x)).catch(() => undefined)
        }}
      >
        {t('run.cancel')}
      </Button>
    )
  } else if (c.state === 'ok') {
    body = (
      <div className="flex flex-col items-center pt-2 text-center">
        <SuccessCheck />
        <h3 className="mt-4 mb-4 type-title-3">{t('run.ok')}</h3>
        <ResultView text={c.result?.text} structured={c.result?.structured} ctx={ctx} />
      </div>
    )
    footer = (
      <Button variant="filled" size="lg" onClick={onClose}>
        {t('common.done')}
      </Button>
    )
  } else if (c.state === 'cancelled') {
    body = <Outcome icon="none" title={t('run.cancelled')} />
    footer = (
      <Button variant="filled" size="lg" onClick={onClose}>
        {t('common.close')}
      </Button>
    )
  } else {
    const text = c.state === 'failed' ? c.result?.text : c.error ? t(`error.${c.error.code}`, { defaultValue: t('error.generic') }) : t('error.generic')
    body = <Outcome icon="warning" title={t('run.failed')} text={text} />
    footer = (
      <>
        <Button variant="filled" size="lg" onClick={retry}>
          {t('common.retry')}
        </Button>
        <Button variant="plain" size="lg" onClick={onClose}>
          {t('common.close')}
        </Button>
      </>
    )
  }

  return (
    <>
      {body}
      {footer && <SheetFooter>{footer}</SheetFooter>}
      <ActionSheet
        open={confirming}
        title={t('form.confirm', { title: toolTitle(tool, lang) })}
        action={toolTitle(tool, lang)}
        onConfirm={() => {
          setConfirming(false)
          submit(true)
        }}
        onCancel={() => {
          setConfirming(false)
          if (noFields) onClose()
        }}
      />
    </>
  )
}

/** runningCallOf finds the running call of a tool, for a 409 call_running that did not name it. */
async function runningCallOf(tool: string): Promise<string | undefined> {
  try {
    const list = await homeApi.get<List<Call>>('/calls', { query: { state: 'running' } })
    return list.items.find((c) => c.tool === tool)?.id
  } catch {
    return undefined
  }
}

function buildArgsForEmpty(values: FormValues) {
  const args: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(values)) if (v !== undefined && v !== '') args[k] = v
  return args
}

function Outcome({ icon, title, text }: { icon: 'warning' | 'none'; title: string; text?: string }) {
  return (
    <div className="flex flex-col items-center pt-2 pb-2 text-center">
      {icon === 'warning' && <TriangleAlert aria-hidden className="size-14 text-warning" strokeWidth={1.75} />}
      <h3 className="mt-3 type-title-3">{title}</h3>
      {text && <p className="mt-2 max-w-md type-body whitespace-pre-line text-label-2">{text}</p>}
    </div>
  )
}

/**
 * Question is what a running call asks the person who started it: the message, the form of the question's schema
 * (the tool forms' engine), Continue and Cancel. Cancel closes the question (action "cancel"): the tool undoes what it
 * started and the hub ends the call as cancelled.
 */
function Question({ call, input }: { call: Call; input: CallInput }) {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const lang = currentLang()
  const tool = useMemo(() => questionTool(call, input), [call, input])
  const fields = useMemo(() => buildFields(tool, lang), [tool, lang])
  const [values, setValues] = useState<FormValues>(() => initialValues(fields))
  const [errors, setErrors] = useState<FieldErrors>({})
  const [otherErrors, setOtherErrors] = useState<string[]>([])
  const [sending, setSending] = useState<'accept' | 'cancel'>()
  const form = useRef<HTMLFormElement>(null)
  const messageId = useId()

  // The first field takes the focus when the question appears (each question mounts anew: see its key).
  useEffect(() => {
    const id = requestAnimationFrame(() => form.current?.querySelector<HTMLElement>('input, select, textarea, button')?.focus())
    return () => cancelAnimationFrame(id)
  }, [])

  const answer = async (action: 'accept' | 'cancel', content?: Record<string, unknown>) => {
    setSending(action)
    setOtherErrors([])
    try {
      const next = await homeApi.post<Call>(`/calls/${seg(call.id)}/input`, { question: input.id, action, content })
      // An event may have moved the call on first (the question gone, the next one, the end): that one is newer.
      qc.setQueryData<Call>(hq.call(next.id), (old) => (old && old.input?.id !== input.id ? old : next))
    } catch (err) {
      if (isApiError(err, 'no_question')) {
        // Answered elsewhere, replaced by a newer question, or the call ended: show the call as it is now.
        toast(errorText(err, t), 'info')
        void qc.invalidateQueries({ queryKey: hq.call(call.id) })
      } else if (isInvalid(err)) {
        const mapped = serverErrors(tool, fields, invalidFields(err), t)
        setErrors(mapped.errors)
        setOtherErrors(mapped.other.length ? mapped.other : Object.keys(mapped.errors).length ? [] : [errorText(err, t)])
      } else {
        toast(errorText(err, t), 'warning')
      }
    } finally {
      setSending(undefined)
    }
  }

  const submit = () => {
    const v = validate(tool, fields, values, t)
    setErrors(v.errors)
    if (Object.keys(v.errors).length > 0) {
      requestAnimationFrame(() => form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus())
      return
    }
    void answer('accept', v.args)
  }

  return (
    <>
      <form
        id="question-form"
        ref={form}
        noValidate
        aria-labelledby={messageId}
        onSubmit={(e) => {
          e.preventDefault()
          submit()
        }}
      >
        <div aria-live="polite" className="mb-5">
          <p id={messageId} className="type-title-3 text-balance">
            {questionMessage(input, lang)}
          </p>
        </div>
        <SchemaForm
          fields={fields}
          values={values}
          errors={errors}
          onChange={(v) => setValues(v)}
          onBlur={(pointer) => {
            const v = validate(tool, fields, values, t)
            setErrors((old) => {
              const rest = Object.fromEntries(Object.entries(old).filter(([k]) => k !== pointer))
              return v.errors[pointer] ? { ...rest, [pointer]: v.errors[pointer] } : rest
            })
          }}
        />
        {otherErrors.length > 0 && (
          <p role="alert" className="mt-4 type-footnote text-danger-text">
            {otherErrors.join(' ')}
          </p>
        )}
      </form>
      <SheetFooter>
        <Button type="submit" form="question-form" variant="filled" size="lg" loading={sending === 'accept'} disabled={!!sending}>
          {t('run.answer')}
        </Button>
        <Button variant="plain" size="lg" loading={sending === 'cancel'} disabled={!!sending} onClick={() => void answer('cancel')}>
          {t('run.cancel')}
        </Button>
      </SheetFooter>
    </>
  )
}

/** Running shows a call's progress: spinner or bar, the message, the elapsed time, "slow". */
function Running({ call, tool }: { call?: Call; tool: Tool }) {
  const { t } = useTranslation()
  const lang = currentLang()
  const now = useNow(250)
  const started = call ? new Date(call.startedAt).getTime() : now
  const elapsed = Math.max(0, now - started)
  const timeout = call?.timeoutMs ?? tool.timeoutMs
  const long = timeout >= 30_000
  const message = progressMessage(call?.progress, lang)
  const total = call?.progress?.total
  return (
    <div className="flex flex-col items-center gap-4 pt-4 pb-2 text-center">
      {total ? (
        <div className="flex w-full max-w-xs flex-col gap-2">
          <ProgressBar value={(call?.progress?.progress ?? 0) / total} />
          <span className="type-footnote text-label-2 tabular-nums">
            {t('run.progress', { progress: call?.progress?.progress ?? 0, total })}
          </span>
        </div>
      ) : (
        <Spinner size="lg" />
      )}
      <div aria-live="polite" className="w-full">
        {message ? (
          <p className="type-title-3 text-balance">{message}</p>
        ) : (
          long && (
            <div className="w-full rounded-lg bg-fill px-4 py-3 text-left">
              <div className="type-footnote font-semibold text-label-2">{t('run.meanwhile')}</div>
              <p className="mt-1 type-body">{toolDescription(tool, lang)}</p>
            </div>
          )
        )}
      </div>
      <p className="type-subheadline text-label-2 tabular-nums">
        {fmtClock(elapsed)}
        {long && ` ${t('run.of', { total: fmtClock(timeout) })}`}
      </p>
      {elapsed >= timeout * 0.8 && <p className="type-footnote text-warning-text">{t('run.slow')}</p>}
    </div>
  )
}
