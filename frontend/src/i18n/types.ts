export type Lang = 'zh' | 'en'

export type Dict = Record<string, string | Record<string, { title: string; desc: string }>>
