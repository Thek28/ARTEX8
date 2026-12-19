// 新建 / 编辑模型配置时的「快速预设」。
//
// 为什么要有它：原来新建一个配置要手填名称、格式、模型、Base URL 四样，
// 而其中格式和 Base URL 对同一个供应商永远是固定的（换的只有模型名和 Key）。
// 选一次预设就把这两个填好，剩下的留给用户。
//
// 数据来源：供应商官方文档的公开端点。模型名给的是一条**常见**取值，不是唯一
// 正确答案 —— 各家模型迭代很快，用户按自己账号实际可用的改即可。

export type LlmFormat = "anthropic" | "openai" | "openai-responses";

export interface LlmPreset {
  /** 下拉里显示的名字 */
  label: string;
  /** 分组，便于在长列表里定位 */
  group: "自建" | "国内" | "海外" | "聚合/中转";
  format: LlmFormat;
  baseUrl: string;
  /** 建议的模型名；空串表示不预填，只给 placeholder */
  model: string;
  /** 模型输入框的占位提示（预设 model 为空时用） */
  modelHint?: string;
  /** 选中后显示的一行说明 */
  hint?: string;
}

export const LLM_PRESETS: LlmPreset[] = [
  // ── 自建 / 私有部署 ─────────────────────────────────────────────────
  // 排在最前面：这类是用户自己跑的，最常用，不该埋在一堆官方供应商下面。
  {
    label: "乐视无审查",
    group: "自建",
    format: "openai",
    baseUrl: "https://www.dahurj999.top/v1",
    model: "deepseek-v4.1-flash-abliterated",
    modelHint: "该站还提供非 abliterated 的 deepseek-v4.1-flash（会拒答）",
    hint: "私有部署的无审查模型（不拒答）",
  },

  // ── 国内 ────────────────────────────────────────────────────────────
  {
    label: "DeepSeek 官方",
    group: "国内",
    format: "openai",
    baseUrl: "https://api.deepseek.com",
    model: "deepseek-chat",
    hint: "OpenAI 兼容格式；推理模型用 deepseek-reasoner",
  },
  {
    label: "DeepSeek 官方（Anthropic 兼容）",
    group: "国内",
    format: "anthropic",
    baseUrl: "https://api.deepseek.com/anthropic",
    model: "deepseek-chat",
    hint: "走 Anthropic Messages 协议，部分 Agent 框架对此兼容更好",
  },
  {
    label: "月之暗面 Kimi",
    group: "国内",
    format: "openai",
    baseUrl: "https://api.moonshot.cn/v1",
    model: "moonshot-v1-auto",
  },
  {
    label: "智谱 GLM",
    group: "国内",
    format: "openai",
    baseUrl: "https://open.bigmodel.cn/api/paas/v4",
    model: "glm-4-plus",
  },
  {
    label: "智谱 GLM Coding 套餐",
    group: "国内",
    format: "openai",
    baseUrl: "https://open.bigmodel.cn/api/coding/paas/v4",
    model: "glm-4.6",
    hint: "Coding 套餐专用端点，与普通 API 额度分开计费",
  },
  {
    label: "阿里通义千问",
    group: "国内",
    format: "openai",
    baseUrl: "https://dashscope.aliyuncs.com/compatible-mode/v1",
    model: "qwen-max",
  },
  {
    label: "MiniMax（Anthropic 兼容）",
    group: "国内",
    format: "anthropic",
    baseUrl: "https://api.minimaxi.com/anthropic",
    model: "MiniMax-M2",
  },
  {
    label: "硅基流动 SiliconFlow",
    group: "国内",
    format: "openai",
    baseUrl: "https://api.siliconflow.cn/v1",
    model: "deepseek-ai/DeepSeek-V3",
    hint: "聚合多家开源模型，模型名带厂商前缀",
  },
  {
    label: "小米 MiMo",
    group: "国内",
    format: "openai",
    baseUrl: "https://api.xiaomimimo.com/v1",
    model: "mimo-v2.5",
  },

  // ── 海外 ────────────────────────────────────────────────────────────
  {
    label: "OpenAI",
    group: "海外",
    format: "openai",
    baseUrl: "https://api.openai.com/v1",
    model: "gpt-4o",
  },
  {
    label: "OpenAI（Responses API）",
    group: "海外",
    format: "openai-responses",
    baseUrl: "https://api.openai.com/v1",
    model: "gpt-4o",
    hint: "新版 Responses 接口；支持服务端会话与内置工具，但部分中转不支持",
  },
  {
    label: "Anthropic",
    group: "海外",
    format: "anthropic",
    baseUrl: "https://api.anthropic.com",
    model: "claude-sonnet-4-5",
  },
  {
    label: "xAI Grok",
    group: "海外",
    format: "openai",
    baseUrl: "https://api.x.ai/v1",
    model: "grok-4",
  },
  {
    label: "Groq",
    group: "海外",
    format: "openai",
    baseUrl: "https://api.groq.com/openai/v1",
    model: "llama-3.3-70b-versatile",
    hint: "推理速度极快，适合做轻量分类 / 判定类调用",
  },
  {
    label: "Mistral",
    group: "海外",
    format: "openai",
    baseUrl: "https://api.mistral.ai/v1",
    model: "mistral-large-latest",
  },
  {
    label: "Google Gemini（OpenAI 兼容）",
    group: "海外",
    format: "openai",
    baseUrl: "https://generativelanguage.googleapis.com/v1beta/openai",
    model: "gemini-2.0-flash",
    hint: "Gemini 官方提供的 OpenAI 兼容层",
  },

  // ── 聚合 / 中转 ─────────────────────────────────────────────────────
  {
    label: "OpenRouter",
    group: "聚合/中转",
    format: "openai",
    baseUrl: "https://openrouter.ai/api/v1",
    model: "anthropic/claude-sonnet-4.5",
    hint: "模型名格式为 厂商/模型，可直接切换多家",
  },
  {
    label: "OpenRouter（Anthropic 兼容）",
    group: "聚合/中转",
    format: "anthropic",
    baseUrl: "https://openrouter.ai/api",
    model: "anthropic/claude-sonnet-4.5",
  },
  {
    label: "自建中转（OpenAI 兼容）",
    group: "聚合/中转",
    format: "openai",
    baseUrl: "",
    model: "",
    modelHint: "填中转站给的模型名",
    hint: "Base URL 填中转站地址，通常以 /v1 结尾",
  },
];

/** 按分组把预设拆好，供下拉渲染。 */
export function groupedLlmPresets(): { group: string; items: LlmPreset[] }[] {
  const order: LlmPreset["group"][] = ["自建", "国内", "海外", "聚合/中转"];
  return order
    .map((group) => ({ group, items: LLM_PRESETS.filter((p) => p.group === group) }))
    .filter((g) => g.items.length > 0);
}

/**
 * 反查：当前 form 值是否正好等于某个预设。
 *
 * 只比 format + baseUrl —— 模型名用户多半改过，拿它比会导致永远匹配不上、
 * 下拉一直显示「自定义」。
 */
export function matchLlmPreset(format: string, baseUrl: string): LlmPreset | undefined {
  const norm = (s: string) => s.trim().replace(/\/+$/, "").toLowerCase();
  const f = norm(baseUrl);
  if (!f) return undefined;
  return LLM_PRESETS.find((p) => p.format === format && norm(p.baseUrl) === f);
}
