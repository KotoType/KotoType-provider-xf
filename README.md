# KotoType-provider-xf

[KotoType](https://github.com/KotoType/KotoType) 的外部语音识别模块，实现标准 `--manifest` / `--recognize` 管道协议，支持普通话、多方言及多语种流式语音识别与领域优化。

## 使用方法

将编译好的 `kototype-provider-xf.exe` 放入 KotoType 同目录下的 `providers/` 文件夹（或配置目录下的 `providers/` 文件夹），重启或重新打开 KotoType 设置窗口即可自动识别加载。

## 构建

```powershell
$env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"
go build -trimpath -ldflags "-s -w -X main.version=v0.1.0" -o dist/kototype-provider-xf.exe .
```
