import fs from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { build } from 'vite'

// Always produce a minified production bundle regardless of the caller's shell NODE_ENV.
process.env.NODE_ENV = 'production'

const keepOldAssets = process.argv.includes('--keep-old')
const root = path.dirname(fileURLToPath(import.meta.url))
const templatesDir = path.resolve(root, '../lajdnsma-go/internal/web/templates')
const assetsDir = path.join(templatesDir, 'assets')

// Existing resources survive a failed build.
const staging = await fs.mkdtemp(path.join(root, '.build-'))
try {
  await build({
    root,
    mode: 'production',
    build: { outDir: staging, emptyOutDir: true },
  })
  await fs.mkdir(assetsDir, { recursive: true })

  const stagedAssetsDir = path.join(staging, 'assets')
  const builtAssetNames = new Set(await fs.readdir(stagedAssetsDir))
  builtAssetNames.add('favicon.ico')

  await fs.cp(stagedAssetsDir, assetsDir, { recursive: true })
  await fs.copyFile(path.join(staging, 'favicon.ico'), path.join(assetsDir, 'favicon.ico'))

  const html = (await fs.readFile(path.join(staging, 'index.html'), 'utf8'))
    .replace('href="/favicon.ico"', 'href="/assets/favicon.ico"')
  const temporaryIndex = path.join(templatesDir, '.index.html.tmp')
  await fs.writeFile(temporaryIndex, html)
  await fs.rename(temporaryIndex, path.join(templatesDir, 'index.html'))

  if (!keepOldAssets) {
    for (const existing of await fs.readdir(assetsDir)) {
      if (!builtAssetNames.has(existing)) {
        await fs.rm(path.join(assetsDir, existing), { recursive: true, force: true })
      }
    }
    console.log('构建完成（production），模板已更新并清理过期静态资源。')
  } else {
    console.log('构建完成（production），模板已更新；已有资源保留以兼容打开中的页面。')
  }
} finally {
  await fs.rm(staging, { recursive: true, force: true })
}
