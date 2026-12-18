/** @type {import('tailwindcss').Config} */
//
// Vesta "True Black" theme. Token names are kept from the previous theme so every
// existing utility class keeps resolving; only the values changed. All neutrals have
// equal RGB channels (no blue cast). Amber marks the one primary action and the
// current selection -- nothing else.
const sans = ['"Geist Variable"', 'Geist', 'ui-sans-serif', 'system-ui', '-apple-system', 'Segoe UI', 'sans-serif']
const mono = ['"Geist Mono Variable"', '"Geist Mono"', 'ui-monospace', 'SFMono-Regular', 'Menlo', 'monospace']

export default {
  content: ['./index.html', './src/**/*.{js,ts,jsx,tsx}'],
  theme: {
    extend: {
      colors: {
        // 0 canvas · 1 sidebar · 2 panel · 3 raised (menus, table headers, selected nav)
        // 4 hover · 5 strongest fill / divider
        surface: {
          0: '#000000',
          1: '#080808',
          2: '#0D0D0D',
          3: '#141414',
          4: '#1A1A1A',
          5: '#242424',
        },
        border: {
          DEFAULT: '#242424',
          subtle: '#1A1A1A',
          hover: '#2E2E2E',
          // Control edge: the stronger line that says "this is an input".
          strong: '#666666',
        },
        accent: {
          DEFAULT: '#FF9500',
          hover: '#FFAA33',
          // Kept as aliases for existing class names.
          dim: '#CC7700',
          glow: '#FFAA33',
          muted: 'rgba(255, 149, 0, 0.08)',
          soft: 'rgba(255, 149, 0, 0.12)',
        },
        'on-accent': '#000000',
        text: {
          primary: '#FAFAFA',
          secondary: '#A3A3A3',
          // Muted: only on canvas or panel (5.3:1 on #0D0D0D).
          tertiary: '#858585',
          // Decorative only (dividers, disabled glyphs) -- never body text.
          quaternary: '#5C5C5C',
          inverse: '#000000',
        },
        // Reserved for state. Always paired with a word and an icon.
        status: {
          running: '#34D399',
          failed: '#F87171',
          pending: '#FBBF24',
          degraded: '#FB923C',
          sleeping: '#A3A3A3',
          info: '#60A5FA',
          'running-bg': 'rgba(52, 211, 153, 0.08)',
          'failed-bg': 'rgba(248, 113, 113, 0.08)',
          'pending-bg': 'rgba(251, 191, 36, 0.08)',
          'degraded-bg': 'rgba(251, 146, 60, 0.08)',
          'sleeping-bg': 'rgba(163, 163, 163, 0.08)',
          'info-bg': 'rgba(96, 165, 250, 0.08)',
        },
      },
      fontFamily: {
        sans,
        body: sans,
        // The serif display face is retired; anything still asking for it gets Geist.
        display: sans,
        mono,
      },
      fontSize: {
        // PRD §2.1 type scale.
        'page-title': ['26px', { lineHeight: '34px', fontWeight: '600', letterSpacing: '-0.015em' }],
        metric: ['30px', { lineHeight: '36px', fontWeight: '600', letterSpacing: '-0.02em' }],
        section: ['16px', { lineHeight: '24px', fontWeight: '600' }],
        body: ['14px', { lineHeight: '20px' }],
        meta: ['13px', { lineHeight: '18px' }],
        tech: ['13px', { lineHeight: '20px' }],
      },
      borderRadius: {
        panel: '12px',
        control: '8px',
        badge: '6px',
      },
      transitionDuration: {
        DEFAULT: '140ms',
      },
      animation: {
        'fade-in': 'fadeIn 160ms ease-out both',
        'slide-up': 'fadeIn 160ms ease-out both',
        'slide-up-delayed': 'fadeIn 160ms ease-out both',
        'drawer-in': 'drawerIn 160ms ease-out both',
        // Retired decorative animations resolve to nothing.
        'glow-pulse': 'none',
        'border-glow': 'none',
        float: 'none',
        shimmer: 'none',
        'ring-pulse': 'none',
      },
      keyframes: {
        fadeIn: {
          '0%': { opacity: '0' },
          '100%': { opacity: '1' },
        },
        drawerIn: {
          '0%': { transform: 'translateX(16px)', opacity: '0' },
          '100%': { transform: 'translateX(0)', opacity: '1' },
        },
      },
      // No glows, no drop shadows: depth comes from surface steps and hairlines.
      boxShadow: {
        glow: 'none',
        'glow-sm': 'none',
        'glow-lg': 'none',
        card: 'none',
        'card-hover': 'none',
        'inner-glow': 'none',
        'ring-subtle': 'none',
        // Menus and dialogs need separation from what they float over.
        overlay: '0 0 0 1px #242424, 0 16px 48px rgba(0, 0, 0, 0.7)',
      },
    },
  },
  plugins: [],
}
