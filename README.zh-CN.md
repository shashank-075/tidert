<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/tide-logo-dark.svg">
    <img alt="TideRT" src="docs/assets/tide-logo-light.svg" width="360">
  </picture>
</p>

<p align="center"><b>面向产品应用、企业内部运维与自动化工作流的自托管 AI Agent 后端。</b></p>

<p align="center">
  <a href="LICENSING.md"><img alt="License: FSL-1.1-ALv2" src="https://img.shields.io/badge/license-FSL--1.1--ALv2-4F46E5"></a>
  <img alt="Go 1.27" src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white">
  <img alt="Platforms: Linux, macOS, Windows" src="https://img.shields.io/badge/platform-Linux%20%7C%20macOS%20%7C%20Windows-0D1117">
  <a href="https://tidert.com/discord"><img alt="Discord" src="https://img.shields.io/badge/Discord-Join%20community-5865F2?logo=discord&logoColor=white"></a>
</p>

<p align="center">
  <a href="https://tidert.com">官网</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="https://tidert.dev/docs">文档</a> ·
  <a href="#基准测试">基准测试</a> ·
  <a href="runtime/examples">示例</a> ·
  <a href="runtime/ARCHITECTURE.md">架构设计</a> ·
  <a href="https://tidert.com/discord">Discord</a> ·
  <a href="CONTRIBUTING.md">参与贡献</a>
</p>

<p align="center">
  <a href="README.md">English</a> · 简体中文
</p>

---

团队在生产环境中围绕 LangGraph 等框架通常需要自行拼装的一切基础设施，现在由单台普通 Linux 虚拟机上的一个运行时完整交付：Agent 编排、HTTP API 与实时事件流（SSE）、持久化会话、多租户用户隔离、MCP 工具鉴权、人工审批（Human-in-the-loop）、知识库与多渠道接入。生产环境无需 Kubernetes、无需 KVM、无需许可证密钥。你自己的模型，你自己的基础设施，任何后端语言均可通过 HTTP/SSE 直接接入。

你的业务系统通过 MCP 暴露工具并通过令牌交换识别用户，前端界面直接调用会话 API，无需在引擎外重复造轮子。

## 快速开始

五分钟内从零跑通你的第一个 Agent。你需要准备一个模型 API Key（下文以 OpenAI 为例；Anthropic、DeepSeek、本地 Ollama 或任何兼容 OpenAI 协议的模型供应商用法完全相同）。

**1. 安装。** Linux 与 macOS：

```bash
curl -fsSL https://get.tidert.dev | bash
export PATH="$HOME/.local/bin:$PATH"
```

Windows（PowerShell）：`iex "& { $(irm https://get.tidert.dev/install.ps1) }"`。若从源码编译（需 Go 1.27+ 与 `make`）：`git clone https://github.com/tidert/tidert.git && cd tidert && make -C runtime build`，编译产物 `tided` 与 `tide` 位于 `runtime/bin/`。

**2. 启动运行时**并保持前台运行（默认监听 `127.0.0.1:8000`），在第二个终端验证 CLI 连接：

```bash
tided -config ~/.tide/config.yaml run
```

```bash
tide status
```

若 8000 端口被占用，可通过 `TIDE_SERVER__PORT=8100` 指定端口，并通过 `export TIDE_URL=http://127.0.0.1:8100` 让 CLI 指向新地址。

**3. 声明一个 Agent。** 保存为 `my-app/app.yaml`：

```yaml
schema_version: 1

app:
  app_id: my-app
  name: My App
  version: "0.1.0"

runtime:
  mode: conversation

agents:
  - id: main
    role: worker
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
    system_prompt: You are a helpful assistant. Be concise.
```

**4. 安装应用、配置密钥并开始对话。**

```bash
tided lint my-app                         # 可选：安装前校验配置清单
tide install ./my-app
tide secret set my-app OPENAI_API_KEY    # 交互式输入密钥，切勿明文写入 app.yaml
tide chat my-app
```

下一步：为 Agent 挂载工具（[应用配置示例](#应用配置示例)）、接入你自己的产品（[Connect your product](runtime/examples/connect-your-product)），或浏览 [`runtime/examples`](runtime/examples)。

**偏好 Docker？** 一条命令启动运行时、模型网关与控制台：

```bash
./deploy/quickstart/up.sh
```

随后打开控制台 http://127.0.0.1:8080 添加模型供应商，并通过 http://127.0.0.1:8000 与 Agent 通信。

## 为什么选择 TideRT

**开箱即用的生产级后端，而非仅提供一个循环的框架。** 框架只给你模型与工具的调用循环；TideRT 将 API 服务、终端用户鉴权、会话持久化、崩溃恢复、人工审批、配额控制、断线可恢复流式传输与多渠道集成融为一体。

**以清单文件（Manifest）管理 Agent。** 模型、角色、并行子 Agent、工具以及需要人工审批的敏感操作全部声明在单个 YAML 文件中，纳入 Git 版本控制、代码审查与发布流程。

**随处可运行。** 支持 cgroups v2 的主流 Linux、SQLite 或 Postgres。单台虚拟机即可承载生产流量；支持 Kubernetes，但绝不强制依赖。

**天生高性能。** 每个活跃会话独立运行于轻量协程，热路径上零数据库查询；敏感操作运行在 `bubblewrap` 沙箱中（禁网、非特权用户、仅工作目录可写）。

**按客户或团队精细化核算成本。** 内置的 LLM 与 MCP 网关按客户或团队、Agent 与会话追踪配额、Token 消耗与密钥健康度；构建 SaaS 时可直接启用套餐限额与 Stripe 计费集成。

**全链路可观测。** 网关控制台将每次对话呈现为完整的调用瀑布流（Trace）：每次模型调用与工具调用的耗时、成本以及注入上下文的 Token 增量一目了然。故障按根因自动聚合，并支持推送告警至 Telegram、Slack 或自定义 Webhook。

**用真实历史会话验证每一次变更（Replay & Eval）。** 将线上真实会话冻结为数据集，在新版运行时、新模型或新 Prompt 上一键回放，并排对比成本、上下文、耗时与工具调用差异。详见 [Replay a conversation](docs-site/docs/howtos/replay-a-conversation.md)。

**模型中立与标准协议。** 支持 Anthropic、OpenAI、DeepSeek、本地 Ollama 或任何 OpenAI 兼容接口；工具层原生采用标准 MCP 协议。

## 基准测试

与 LangGraph（FastAPI + Postgres/SQLite checkpointer，每核单 worker，相同 Agent 与相同本地 Mock 模型，4 核 GitHub Runner 连续 3 次取中位数，TideRT `v0.2.0-17` vs `langgraph 1.3.3`）的可复现对比测试：

| 测试场景（Postgres） | TideRT | LangGraph | 吞吐倍数 |
|---|---|---|---|
| 运行时自身开销 · 100 并发会话 | 512 turns/s (p99 461 ms) | 149 turns/s (p99 1008 ms) | **3.4×** |
| 1 秒延迟模型 · 1,000 并发会话 | 399 turns/s (p99 3.4 s) | 132 turns/s (p99 9.5 s) | **3.0×** |
| 长对话场景 · 60 轮对话（10 并发） | 367 turns/s (p99 52 ms) | 45 turns/s (p99 638 ms) | **8.2×** |

单轮服务端 CPU 耗时降低约 5 倍（`4.1 ms` vs `21.7 ms`）。在高并发下 TideRT 会占用比 LangGraph 更多的内存以保持活跃会话常驻：包含内存占用与 SQLite 测试在内的完整数据均公开在 [完整基准测试报告](runtime/bench/results/2026-12-14-github-runner.md) 与 [TideRT vs LangGraph 架构对比](https://tidert.com/vs/langgraph) 中。你可以通过 [`runtime/bench/suite.sh`](runtime/bench/README.md) 在本地自行复现。

## 接入你的业务系统

| 步骤 | 你的产品侧操作 | 运行时接口 |
|---|---|---|
| 1. 声明 Agent | 配置模型、指令、技能、授权工具及需人工审批的敏感操作 | `app.yaml` 清单 |
| 2. 暴露业务工具 | 通过 MCP 暴露内部或产品工具；运行时携带当前用户的令牌与权限发起调用 | MCP 模块 |
| 3. 识别终端用户 | 将业务身份认证签发的令牌交换为限定作用域的运行时令牌 | OAuth 令牌交换 / `Runtime-User` |
| 4. 发起流式会话 | 创建会话、发送消息并订阅支持按事件 ID 断线续传的实时流 | `/v1/conversations`、`/v1/events` (SSE) |
| 5. 人工审批确认 | 敏感操作自动挂起并等待用户在业务 UI 中点击批准或拒绝 | `/v1/conversations/{id}/approvals` |
| 6. 扩展渠道与知识库 | 接入 WhatsApp、Telegram、语音或检索增强知识库 | Channels、Knowledge |

可在本地直接运行完整端到端示例 [Connect your product](runtime/examples/connect-your-product)。若暂未接入外部身份提供商，执行 `tided key create --agent <app_id>` 即可一键签发 API Key。

## 应用配置示例

```yaml
schema_version: 1

app:
  app_id: assistant
  name: Assistant
  version: "1.0.0"

runtime:
  mode: conversation
  direct_modules:
    - filesystem
    - bash
    - http

agents:
  - id: main
    role: worker
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      temperature: 0.3
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
    system_prompt: |
      You are a helpful assistant with filesystem, shell, and HTTP tools.
```

## 仓库目录结构

| 目录 | 说明 | Go Module |
|---|---|---|
| [`runtime/`](runtime) | Agent 运行时：守护进程 `tided`、Worker、应用配置语言、内置模块与模块 SDK（`runtime/pkg`）。内部架构详见 [runtime/ARCHITECTURE.md](runtime/ARCHITECTURE.md) | `github.com/tidert/tidert/runtime` |
| [`gateway/`](gateway) | 模型网关：多供应商路由、故障切换、密钥管理、配额、用量与成本核算 | `github.com/tidert/tidert/gateway` |
| [`dashboard/`](dashboard) | 网关 Web 控制台（链路追踪、回放评测、用量看板） | (TypeScript) |

周边目录：[`clients/`](clients)（命令行工具与客户端）、[`deploy/`](deploy)（一键启动编排与 systemd 服务模板）、[`docs-site/`](docs-site)（文档站点）。

## 社区与参与贡献

欢迎来自全球各地的开发者提交 Issue、示例、SDK 与 Pull Request！

- [Discord 社区](https://tidert.com/discord)：技术答疑（`#help`）、作品展示（`#showcase`）与贡献者讨论（`#contributors`）。
- [官网](https://tidert.com) · [文档](https://tidert.dev/docs) · [LinkedIn](https://tidert.com/linkedin)。
- [CONTRIBUTING.md](CONTRIBUTING.md)：本地构建、测试与提交 PR 的规范指南（可从带有 `good first issue` 标签的任务开始）。
- [GOVERNANCE.md](GOVERNANCE.md) 与 [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md)。
- 安全漏洞请通过 [SECURITY.md](SECURITY.md) 私密上报。

## 开源许可

可免费用于个人或商业产品（含自有业务系统的生产部署、嵌入与修改）。

| 组件 | 许可证 |
|---|---|
| 运行时（`runtime/`）与模型网关（`gateway/`） | [FSL-1.1-ALv2](LICENSE)：除将 TideRT 作为竞争性托管 Agent 运行时对外售卖外，允许一切使用与修改；每个版本在发布满两年后自动转为 Apache-2.0。 |
| 模块与中间件 SDK（`runtime/pkg/`）、CLI 与客户端（`clients/`）、控制台（`dashboard/`）、示例（`runtime/examples/`） | [Apache-2.0](runtime/pkg/LICENSE) |
| 企业版特性（`ee/` 目录） | [TideRT Enterprise License](LICENSE_EE.md)：开发测试免费，生产环境按订阅授权 |

常见问题详见 [LICENSING.md](LICENSING.md)，商标规范见 [TRADEMARKS.md](TRADEMARKS.md)，第三方组件声明见 [NOTICE](NOTICE)。
