// 最小示例：声明一个 greet 工具，并在 apply 里注册实现。
export const meta = {
  name: 'hello',
  description: '最小问候示例',
}

export const tools = [
  {
    name: 'greet',
    description: '按 who 返回一句问候',
    parameters: {
      type: 'object',
      properties: {
        who: { type: 'string', description: '被问候的人' },
      },
      required: ['who'],
    },
  },
]

export function apply(ctx, api) {
  api.register('greet', async (args) => {
    const who = String(args?.who ?? '').trim() || '朋友'
    return `你好，${who}！`
  })
}
