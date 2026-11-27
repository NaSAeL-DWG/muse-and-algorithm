# 贡献指南

感谢关注并参与「缪斯与算法（Muse & Algorithm）」的开发与改进。

## 开发环境要求

- **Go**: `1.27.3`（与 `backend/go.mod`、`distributed-trial/*/go.mod` 保持一致）
- **Node.js**: `>= 22.12.0` 与配套 `npm`
- **Python 3**（可选）：运行 `scripts/smoke.py`、`scripts/backup.py`、`scripts/load_test.py`

## 仓库模块概览

- `backend/`：主服务 HTTP/WebSocket 入口、业务状态机、审核、配额、SQLite 迁移与本地媒体处理
- `frontend/`：Vue 3 + TypeScript 三端页面、状态恢复、Canvas 海报与 Playwright 浏览器测试
- `distributed-trial/`：独立国内生图与对象存储执行器（`domestic-node/`）及联调验证台（`main-node/`、`web/`）
- `docs/`：用户文档（`user-guide/`）、开发文档（`developer-guide/`）、产品与技术规格（`specs/`）与 `openapi.yaml`

## 提交与代码约定

1. **约定式提交（Conventional Commits）**：例如 `feat: 新增画风预设`、`fix: 修复大屏断线重连游标`、`docs: 补充部署排查说明`。
2. **契约优先**：修改后端 HTTP 接口时，同步更新 `docs/openapi.yaml`，并在 `frontend/` 执行 `npm run api:generate` 更新 `src/api/schema.d.ts`。
3. **数据库变更**：在 `backend/migrations/` 新增顺序编号 SQL 迁移文件，同步更新期望的 schema 版本与相关测试。
4. **文档同步**：功能或配置变更时，同步更新 `docs/user-guide/` 或 `docs/developer-guide/` 中对应的当前行为描述。
5. **保护敏感信息**：不要将 `.env`、`secrets.json`、真实 API Key、云服务凭据或个人测试数据提交到仓库。

## 提交前检查

按改动范围运行对应测试；跨模块变更建议完整运行：

```bash
# 1. 主后端
cd backend
go test ./...
go vet ./...
go build ./...

# 2. 前端
cd ../frontend
npm ci
npm run api:generate
npm test
npm run build

# 3. 国内节点与验证台（如涉及）
cd ../distributed-trial/domestic-node && go test ./... && go vet ./...
cd ../main-node && go test ./... && go vet ./...
```

浏览器端到端回归（`frontend/` 目录）：

```bash
npm run test:browser
```

## Pull Request 流程

1. 从主分支拉取新特性或修复分支。
2. 保证新增与修改逻辑具备对应单元测试或浏览器回归用例。
3. 填写 PR 模板中的变更说明、影响范围与实际执行的验证命令。
