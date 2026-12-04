import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

const backend = 'http://127.0.0.1:8080'

export default defineConfig({
  base: './',
  plugins: [vue()],
  server: {
    proxy: {
      '/api': { target: backend },
      '/pki': { target: backend }
    }
  },
  build: {
    outDir: 'dist'
  }
})
