/** @type {import('tailwindcss').Config} */
export default {
  // Theme switching is driven by CSS variables (@media prefers-color-scheme); the dark: prefix is no longer used
  darkMode: 'media',
  content: ['./index.html', './src/**/*.{ts,tsx}'],
  theme: {
    extend: {
      colors: {
        // Semantic tokens: the light and dark themes each map onto the same set of semantics, so page code is theme-agnostic
        bg: 'rgb(var(--c-bg) / <alpha-value>)',
        surface: 'rgb(var(--c-surface) / <alpha-value>)',
        raised: 'rgb(var(--c-raised) / <alpha-value>)',
        ink: 'rgb(var(--c-ink) / <alpha-value>)',
        dim: 'rgb(var(--c-dim) / <alpha-value>)',
        ghost: 'rgb(var(--c-ghost) / <alpha-value>)',
        accent: 'rgb(var(--c-accent) / <alpha-value>)',
        strong: 'rgb(var(--c-strong) / <alpha-value>)',
        ok: 'rgb(var(--c-ok) / <alpha-value>)',
        warn: 'rgb(var(--c-warn) / <alpha-value>)',
        bad: 'rgb(var(--c-bad) / <alpha-value>)',
        // Pre-mixed structural colors (hairlines / soft backgrounds) that bypass alpha
        line: 'var(--line)',
        'line-strong': 'var(--line-strong)',
        'code-bg': 'var(--code-bg)',
        'soft-accent': 'var(--soft-accent)',
        'soft-ok': 'var(--soft-ok)',
        'soft-warn': 'var(--soft-warn)',
        'soft-bad': 'var(--soft-bad)',
        hover: 'var(--hover)',
      },
      fontFamily: {
        sans: [
          'IBM Plex Sans',
          '-apple-system',
          'BlinkMacSystemFont',
          'PingFang SC',
          'HarmonyOS Sans SC',
          'MiSans',
          'Microsoft YaHei',
          'system-ui',
          'sans-serif',
        ],
        mono: ['IBM Plex Mono', 'ui-monospace', 'SFMono-Regular', 'Menlo', 'Consolas', 'monospace'],
      },
      maxWidth: {
        content: '76rem',
      },
    },
  },
  plugins: [],
}
