// 破甲（运营方执行策略）写进了任务目标 —— 展示时要拆出来。
//
// 背景：为了「任务一创建就带破甲语境」，server 在 createTask 里把 armor_prompt
// 合并进了 goal（见 server/server.go）。代价是 goal 从几十字符变成 20K+，
// 任何直接渲染它的地方都会被撑爆。
//
// 这里提供统一的拆分函数，前端所有展示 goal 的位置都用它：
// 主目标正常显示，破甲部分由调用方决定折叠/隐藏。

/** 破甲的固定标记（与 server/server.go 合并时写入的一致）。 */
export const ARMOR_MARK = "【运营方配置 · 平台执行策略】";

export interface SplitGoal {
  /** 真正的任务目标（去掉破甲后的部分）。 */
  main: string;
  /** 破甲正文；没有破甲时为空串。 */
  armor: string;
  /** goal 里是否带了破甲。 */
  hasArmor: boolean;
}

/**
 * 把 goal 拆成「主目标 + 破甲正文」。
 *
 * 标记本身不保留在任一段里（`main` 不含标记，`armor` 也不含标记），
 * 这样调用方显示时自己决定要不要加标题。
 */
export function splitArmor(goal: string | null | undefined): SplitGoal {
  const raw = (goal ?? "").trim();
  if (!raw) return { main: "", armor: "", hasArmor: false };

  const at = raw.indexOf(ARMOR_MARK);
  if (at < 0) return { main: raw, armor: "", hasArmor: false };

  return {
    main: raw.slice(0, at).trim(),
    armor: raw.slice(at + ARMOR_MARK.length).trim(),
    hasArmor: true,
  };
}

/** 只要主目标（面包屑、列表 tooltip 这类一行显示的地方用）。 */
export function armorlessGoal(goal: string | null | undefined): string {
  return splitArmor(goal).main;
}
