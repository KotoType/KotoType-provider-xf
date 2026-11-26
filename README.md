# KotoType-provider-xf

[KotoType](https://github.com/KotoType/KotoType) 的外部语音识别模块，实现标准 `--manifest` / `--recognize` / `--serve` 管道协议，支持普通话、多方言及多语种流式语音识别与领域优化。

协议细节、鉴权格式与服务端实测行为见 [`docs/protocol.md`](docs/protocol.md)。

## 使用方法

将编译好的 `kototype-provider-xf.exe` 放入 KotoType 同目录下的 `providers/` 文件夹（或配置目录下的 `providers/` 文件夹），重启或重新打开 KotoType 设置窗口即可自动识别加载。

## 凭证配置

本仓库不包含任何硬编码第三方凭证，构建时通过本地 `.secret`（已加入 `.gitignore`）注入默认凭证与服务地址，也可在运行时覆盖（优先级从高到低）：

1. **KotoType 设置界面**：将「接口凭证」切换为「自定义服务凭证」，填写兼容接口的 `AppID` / `AppKey` / `AppSecret`（及可选服务地址）。
2. **环境变量**：
   - `KOTOTYPE_XF_APP_ID`
   - `KOTOTYPE_XF_APP_KEY`
   - `KOTOTYPE_XF_APP_SECRET`
   - `KOTOTYPE_XF_ENDPOINT`（可选，需兼容本模块使用的 `hmac username` 鉴权协议，详见 [`docs/protocol.md`](docs/protocol.md)）
3. **构建期 `.secret` 注入**：参考 `.secret.example` 在仓库根目录创建 `.secret`。

## 构建

先复制 `.secret.example` 为 `.secret` 并填入有效凭证（缺少 `.secret` 或必填项时构建会直接失败），然后执行：

```powershell
.\build.ps1 -Version v0.1.0
```
