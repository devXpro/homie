import { describe, expect, it } from 'vitest'
import i18n from '@/i18n'
import { questionMessage, questionTool } from './question'
import { buildFields, initialValues, validate } from './schema'
import type { Call, CallInput } from './types'

const t = i18n.t.bind(i18n)

const call: Call = {
  id: 'c_1',
  tool: 'tv_pair_code',
  pluginId: 'tv',
  title: 'Pair a TV with a code',
  args: { tv: 'tv' },
  state: 'running',
  startedAt: '2026-12-01T10:00:00Z',
  timeoutMs: 180_000,
}

const input: CallInput = {
  id: 'q_1',
  message: 'Enter the code the TV shows on its screen.',
  schema: {
    type: 'object',
    properties: {
      note: { type: 'string' },
      code: { type: 'string', title: 'Code', minLength: 1, maxLength: 16 },
      tries: { type: 'integer', minimum: 1, maximum: 3 },
    },
    required: ['code'],
  },
  i18n: { ru: { message: 'Введите код с экрана телевизора.', properties: { code: 'Код с экрана' } } },
}

describe('questionTool: a call’s question as a form', () => {
  const tool = questionTool(call, input)

  it('labels fields from the question’s translations, then the schema title, then the name', () => {
    expect(buildFields(tool, 'ru').map((f) => f.label)).toEqual(['Код с экрана', 'Note', 'Tries'])
    expect(buildFields(tool, 'en').map((f) => f.label)).toEqual(['Code', 'Note', 'Tries'])
  })

  it('requires what the schema requires, first', () => {
    expect(buildFields(tool, 'ru').map((f) => [f.name, f.required])).toEqual([
      ['code', true],
      ['note', false],
      ['tries', false],
    ])
  })

  it('validates the answer with the question’s schema', () => {
    const fields = buildFields(tool, 'ru')
    expect(validate(tool, fields, initialValues(fields), t).errors).toEqual({ '/code': 'Заполните это поле' })
    expect(validate(tool, fields, { code: '12345678901234567', tries: 5 }, t).errors).toEqual({
      '/code': 'Не длиннее 16 символов',
      '/tries': 'Не больше 3',
    })
    expect(validate(tool, fields, { code: '12345678', note: '' }, t)).toEqual({ args: { code: '12345678' }, errors: {} })
  })

  it('labels the choices of an MCP enum with its enumNames', () => {
    const choice = questionTool(call, {
      ...input,
      schema: { type: 'object', properties: { input: { type: 'string', enum: ['hdmi1', 'tv'], enumNames: ['HDMI 1', 'Live TV'] } } },
    })
    expect(buildFields(choice, 'en')[0].options).toEqual([
      { value: 'hdmi1', label: 'HDMI 1' },
      { value: 'tv', label: 'Live TV' },
    ])
  })

  it('words the message in the admin’s language, else in English', () => {
    expect(questionMessage(input, 'ru')).toBe('Введите код с экрана телевизора.')
    expect(questionMessage(input, 'en')).toBe('Enter the code the TV shows on its screen.')
    expect(questionMessage({ ...input, i18n: { ru: { properties: { code: 'Код' } } } }, 'ru')).toBe('Enter the code the TV shows on its screen.')
  })
})
