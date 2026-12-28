import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { fileURLToPath, URL } from 'node:url'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  server: {
    port: 5179,
    proxy: {
      '/api': 'http://127.0.0.1:3010',
      '/v1': 'http://127.0.0.1:3010',
      '/health': 'http://127.0.0.1:3010',
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    assetsDir: 'assets',
    rolldownOptions: {
      output: {
        manualChunks(id) {
          if (id.includes('node_modules') && id.includes('/gsap/')) return 'gsap'
          if (id.includes('node_modules') && id.includes('/node_modules/react-router')) return 'router-vendor'
          if (id.includes('node_modules') && (id.includes('/node_modules/react/') || id.includes('/node_modules/react-dom/') || id.includes('/node_modules/scheduler/'))) return 'react-vendor'
          if (id.includes('node_modules') && id.includes('/node_modules/@heroui/react/')) {
            if (['/components/modal/', '/components/popover/', '/components/drawer/', '/components/dropdown/', '/components/select/', '/components/list-box/', '/components/menu/', '/components/alert-dialog/', '/components/toast/', '/components/tooltip/'].some((part) => id.includes(part))) return 'heroui-overlays'
            if (['/components/date-field/', '/components/date-picker/', '/components/date-range-picker/', '/components/calendar/', '/components/range-calendar/', '/components/time-field/'].some((part) => id.includes(part))) return 'heroui-date'
            if (['/components/table/', '/components/pagination/', '/components/tabs/', '/components/accordion/'].some((part) => id.includes(part))) return 'heroui-data'
            return 'heroui-core'
          }
          if (id.includes('node_modules') && (id.includes('/node_modules/@react-aria/') || id.includes('/node_modules/@react-stately/') || id.includes('/node_modules/@internationalized/') || id.includes('/node_modules/@floating-ui/'))) return 'aria-vendor'
          if (id.includes('node_modules') && id.includes('/node_modules/@phosphor-icons/')) return 'icons'
          if (id.includes('node_modules') && (id.includes('/node_modules/recharts/') || id.includes('/node_modules/d3-'))) return 'charts'
        },
      },
    },
  },
})
