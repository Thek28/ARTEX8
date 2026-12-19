import type { NewAssetType } from "@/lib/types";

const ASSET_TYPE_LABELS: Record<NewAssetType, string> = {
  app: "应用",
  endpoint: "接口",
  ip: "IP",
  root_domain: "根域名",
  service: "服务",
  subdomain: "子域名",
};

const TASK_ASSET_SOURCE_LABELS: Record<string, string> = {
  agent: "Agent 发现",
  anchor: "黑板锚点",
  api: "资产 API",
  company: "企业关联",
  legacy: "历史关联",
  manual: "人工加入",
  system: "系统关联",
  task: "任务初始化",
};

export function taskAssetTypeLabel(type: NewAssetType): string {
  return ASSET_TYPE_LABELS[type];
}

export function taskAssetSourceLabel(source: string): string {
  return TASK_ASSET_SOURCE_LABELS[source] ?? source;
}

/**
 * 资产类型的配色。
 *
 * 用途：资产树、资产徽章、发现页里的资产标签。域名 / IP / 服务这些混在一起时，
 * 光靠文字要读半天；一个颜色直接分出来。
 *
 * 与侧栏「资产情报」的青色系呼应，但组内再分：
 *   根域名 · 子域名 · IP · 服务 · 接口 · 应用
 */
const ASSET_TYPE_COLORS: Record<NewAssetType, string> = {
  root_domain: "#9aa0a6", // 青
  subdomain: "#9aa0a6", // 天蓝
  ip: "#9aa0a6", // 紫
  service: "#22c55e", // 绿
  endpoint: "#f59e0b", // 琥珀
  app: "#f43f5e", // 玫红
};

export function taskAssetTypeColor(type: NewAssetType): string {
  return ASSET_TYPE_COLORS[type] ?? "#94a3b8";
}
