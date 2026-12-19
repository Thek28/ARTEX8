export const THEME_MODE_OPTIONS = [
  { label: "Light", value: "light" },
  { label: "Dark", value: "dark" },
  { label: "System", value: "system" },
] as const;

export const THEME_MODE_VALUES = THEME_MODE_OPTIONS.map((o) => o.value);
export type ThemeMode = (typeof THEME_MODE_VALUES)[number];
export type ResolvedThemeMode = "light" | "dark";

// --- generated:themePresets:start ---

export const THEME_PRESET_OPTIONS = [
  {
    label: "Default",
    value: "default",
    primary: {
      light: "oklch(0.205 0 0)",
      dark: "oklch(0.922 0 0)",
    },
  },
  {
    label: "Black Crimson",
    value: "graphite",
    primary: {
      light: "#a9232b",
      dark: "#cf3f42",
    },
  },
  {
    label: "Navy Ink 深海军蓝",
    value: "skin-navy",
    primary: {
      light: "#4f8dfd",
      dark: "#4f8dfd",
    },
  },
  {
    label: "Espresso 深咖啡",
    value: "skin-espresso",
    primary: {
      light: "#c89258",
      dark: "#c89258",
    },
  },
  {
    label: "Deep Emerald 墨绿",
    value: "skin-emerald",
    primary: {
      light: "#3ecf8e",
      dark: "#3ecf8e",
    },
  },
  {
    label: "Indigo Dusk 靛紫",
    value: "skin-indigo",
    primary: {
      light: "#8b7bff",
      dark: "#8b7bff",
    },
  },
  {
    label: "Oxblood 酒红黑",
    value: "skin-oxblood",
    primary: {
      light: "#d4564f",
      dark: "#d4564f",
    },
  },
  {
    label: "Bone 象牙白",
    value: "skin-bone",
    primary: {
      light: "#1b1a17",
      dark: "#1b1a17",
    },
  },
  {
    label: "Brutalist",
    value: "brutalist",
    primary: {
      light: "oklch(0.6489 0.237 26.9728)",
      dark: "oklch(0.7044 0.1872 23.1858)",
    },
  },
  {
    label: "Claude Warm",
    value: "claude",
    primary: {
      light: "#cc785c",
      dark: "#cc785c",
    },
  },
  {
    label: "Neon Cyber",
    value: "neon",
    primary: {
      light: "oklch(0.46 0.13 225)",
      dark: "oklch(0.78 0.145 200)",
    },
  },
  {
    label: "Terminal Ops",
    value: "ops",
    primary: {
      light: "oklch(0.55 0.13 195)",
      dark: "oklch(0.72 0.150 195)",
    },
  },
  {
    label: "Soft Pop",
    value: "soft-pop",
    primary: {
      light: "oklch(0.5106 0.2301 276.9656)",
      dark: "oklch(0.6801 0.1583 276.9349)",
    },
  },
  {
    label: "Tangerine",
    value: "tangerine",
    primary: {
      light: "oklch(0.64 0.17 36.44)",
      dark: "oklch(0.64 0.17 36.44)",
    },
  },
] as const;

export const THEME_PRESET_VALUES = THEME_PRESET_OPTIONS.map((p) => p.value);

export type ThemePreset = (typeof THEME_PRESET_OPTIONS)[number]["value"];

// --- generated:themePresets:end ---
