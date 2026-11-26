# KotoType-provider-xf

[KotoType](https://github.com/KotoType/KotoType) 的外部语音识别模块，实现标准 `--manifest` / `--recognize` / `--serve` 管道协议，支持普通话、多方言及多语种流式语音识别与领域优化。

## 使用方法

将编译好的 `kototype-provider-xf.exe` 放入 KotoType 同目录下的 `providers/` 文件夹（或配置目录下的 `providers/` 文件夹），重启或重新打开 KotoType 设置窗口即可自动识别加载。

## 自定义凭证（可选）

默认内置兼容端点，如需切换为自己的讯飞开放平台凭证，可通过环境变量或请求 `options`（`app_id` / `app_key` / `app_secret` / `endpoint`）覆盖：

- `KOTOTYPE_XF_APP_ID`
- `KOTOTYPE_XF_APP_KEY`
- `KOTOTYPE_XF_APP_SECRET`
- `KOTOTYPE_XF_ENDPOINT`（例如 `wss://iat-api.xfyun.cn/v2/iat`）

## 构建

```powershell
$env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"
go build -trimpath -ldflags "-s -w -X main.version=v0.1.0" -o dist/kototype-provider-xf.exe .
```
