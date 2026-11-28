# tools/browserless

把一次 Playwright 流程接到 Browserless 托管浏览器。`check.mjs` 用 CDP 连到
Browserless 的 Chromium，打开 <https://example.com/> 并打印标题；token 只从环境变量
`BROWSERLESS_TOKEN` 读，不落进仓库。

`playwright-core` 只带协议实现、不下载浏览器二进制——浏览器在 Browserless 一侧跑，
本机只要有 Node 18+（自动读 `.env` 需要 20.12+，低版本用 shell 变量）即可。

## 准备

1. 在 <https://browserless.io/account/> 复制 API token。
2. `Copy-Item .env.example .env`，把 token 填进 `.env` 的 `BROWSERLESS_TOKEN=`（`.env` 已被 `.gitignore` 忽略）。
3. 装依赖：`npm ci`（本目录已有 `package-lock.json`）。

## 跑一次

```powershell
cd tools/browserless
npm run check
```

```
connecting to Browserless at wss://production-sfo.browserless.io ...
Browserless answered: https://example.com/ title is "Example Domain"
```

没设 token 时脚本直接退出并提示怎么设。也可以不用 `.env`，只在本窗口给变量：

```powershell
$env:BROWSERLESS_TOKEN = "..."
npm run check
```

## 区域端点

默认 US West（`production-sfo`）。换区域设 `BROWSERLESS_ENDPOINT`，例如
`wss://production-lon.browserless.io`，见
<https://docs.browserless.io/baas/connection-url-patterns>。

## 接到别的流程

把流程里的 `chromium.launch()` 换成 `chromium.connectOverCDP(<Browserless endpoint>)`，
其余代码不动；token 一律走 `BROWSERLESS_TOKEN`，不要写死。完整说明见
<https://docs.browserless.io/baas/quick-start>。