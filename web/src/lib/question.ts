// A running call's question (Call.input) as a form: the run sheet draws it with the engine of the tool forms
// (lib/schema.ts), so the question's schema becomes the inputSchema of a Tool made for it.

import type { Call, CallInput, Lang, Tool } from './types'

/** questionTool is the form engine's Tool for a call's question: its schema is the form, its translations the labels. */
export function questionTool(call: Pick<Call, 'tool' | 'pluginId' | 'title' | 'timeoutMs'>, input: CallInput): Tool {
  const i18n: Tool['i18n'] = {}
  for (const [lang, text] of Object.entries(input.i18n ?? {})) {
    if (text?.properties) i18n[lang as Lang] = { properties: text.properties }
  }
  return {
    name: call.tool,
    pluginId: call.pluginId,
    title: call.title,
    description: '',
    audience: 'admin',
    inputSchema: input.schema,
    timeoutMs: call.timeoutMs,
    inventory: false,
    i18n,
  }
}

/** questionMessage is the question in the admin's language, else in English. */
export function questionMessage(input: CallInput, lang: Lang) {
  return input.i18n?.[lang]?.message || input.message
}
