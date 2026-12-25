import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// Development mode: template assets are served by Vite, and /api is proxied to the local Go service
export default defineConfig({
  plugins: [react()],
  server: {
    proxy: { '/api': 'http://127.0.0.1:8080' },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
  },
})
