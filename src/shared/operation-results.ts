/**
 * 控制流结果（不是错误）：用户主动取消文件选择等。
 * 界面不得把它当失败弹提示；生产方与消费方共用常量，避免 'cancelled' 字面量漂移。
 */
export const CANCELED = 'cancelled';
/** 仅用于需要区分「取消」与「失败」的调用方；不得直接展示给用户。 */
export const CONTROL_RESULTS: ReadonlySet<string> = new Set([CANCELED]);
