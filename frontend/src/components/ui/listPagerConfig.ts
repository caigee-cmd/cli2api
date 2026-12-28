export const PAGE_SIZES = [20, 50, 100] as const
export const ACCOUNT_PAGE_SIZES = [20, 50, 100] as const
export type PageSize = (typeof ACCOUNT_PAGE_SIZES)[number]
