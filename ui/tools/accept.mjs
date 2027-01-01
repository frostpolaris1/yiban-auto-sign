/** 本机前端综合验收。verify 包含生产构建，浏览器只验证本次产物。 */
import { spawnSync } from 'node:child_process'

const results = []
function run(gate, command) {
  // 命令全部固定。CI 模式禁止 Playwright 复用正在运行的预览服务。
  const { status: rc, error } = spawnSync(command, {
    shell: true,
    stdio: 'inherit',
    env: { ...process.env, CI: '1' },
  })
  if (error) console.error(error.message)
  results.push({ gate, rc, ok: rc === 0 })
  console.log(`${rc === 0 ? 'PASS' : 'FAIL'} ${gate} (rc=${rc})`)
  return rc === 0
}

const built = run('verify', 'npm run verify')
for (const gate of ['behavior', 'shots']) {
  if (!built) {
    results.push({ gate, rc: null, ok: false, blockedBy: 'verify' })
    console.log(`BLOCKED ${gate} (verify)`)
    continue
  }
  run(gate, `npm run test:${gate} -- --update-snapshots=none --output=test-results/${gate}`)
}

const blocked = results.filter((step) => step.blockedBy).length
const failed = results.filter((step) => !step.ok && !step.blockedBy).length
console.log(JSON.stringify({ platform: process.platform, failed, blocked, total: results.length, results }))
process.exitCode = failed || blocked ? 1 : 0
