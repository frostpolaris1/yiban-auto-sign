import { readFileSync, readdirSync, statSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const dist = join(root, 'work/vision-review/product-dist')
const outName = process.argv[2] || 'product-demo.html'
const out = join(root, 'work/vision-review', outName)
const files = readdirSync(dist)
const cssName = files.find((f) => f.endsWith('.css'))
const jsName = files.find((f) => f.endsWith('.js'))
if (!cssName || !jsName) throw new Error('product-dist missing css/js: ' + files.join(', '))

let css = readFileSync(join(dist, cssName), 'utf8')
let js = readFileSync(join(dist, jsName), 'utf8')

// 版本号单一事实源：仓库根 VERSION 覆盖源码里的占位版本
const appVersion = 'v' + readFileSync(join(root, 'VERSION'), 'utf8').trim()
js = js.split('v0.3.0').join(appVersion)

const fonts = [
  ['/fonts/NotoSansSC-VF-subset.woff2', join(root, 'ui/public/fonts/NotoSansSC-VF-subset.woff2')],
  ['/fonts/Fraunces-subset.woff2', join(root, 'ui/public/fonts/Fraunces-subset.woff2')],
  ['/fonts/Fraunces-num.woff2', join(root, 'ui/public/fonts/Fraunces-num.woff2')],
]
let fontBytes = 0
for (const [url, path] of fonts) {
  if (!css.includes(url)) continue
  const buf = readFileSync(path)
  fontBytes += buf.byteLength
  css = css.split(url).join('data:font/woff2;base64,' + buf.toString('base64'))
}
if (css.includes('/fonts/')) throw new Error('un-inlined font reference remains')

js = js.replace(/<\/script/gi, '<\\/script')
const html = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover" />
<meta name="theme-color" content="#e9eff7" />
<title>签到助手</title>
<script>try{var t=new URLSearchParams(location.search).get('theme');document.documentElement.dataset.theme=t==='dark'?'dark':'light'}catch(e){}</script>
<style>${css}</style>
</head>
<body>
<div id="root"></div>
<script>${js}</script>
</body>
</html>
`
writeFileSync(out, html)
console.log(JSON.stringify({
  out,
  bytes: statSync(out).size,
  css: cssName,
  js: jsName,
  fontBytes,
  cssBytes: Buffer.byteLength(css),
  jsBytes: Buffer.byteLength(js),
}, null, 2))
