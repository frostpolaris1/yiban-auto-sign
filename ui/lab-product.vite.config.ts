import { fileURLToPath, URL } from 'node:url'
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// Demo-only build. Not part of the production UI pipeline.
export default defineConfig({
  plugins: [react()],
  define: {
    'process.env.NODE_ENV': JSON.stringify('production'),
  },
  resolve: {
    alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) },
  },
  build: {
    outDir: fileURLToPath(new URL('../work/vision-review/product-dist', import.meta.url)),
    emptyOutDir: true,
    cssCodeSplit: false,
    minify: true,
    lib: {
      entry: fileURLToPath(new URL('./lab/product/index.tsx', import.meta.url)),
      formats: ['iife'],
      name: 'LabProduct',
      fileName: () => 'product.js',
    },
  },
})
