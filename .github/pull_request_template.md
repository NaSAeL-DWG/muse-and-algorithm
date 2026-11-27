## 变更摘要

说明本次 Pull Request 解决的问题或新增的能力。

## 变更范围

- [ ] 后端 (`backend/`)
- [ ] 前端 (`frontend/`)
- [ ] 双节点与执行器 (`distributed-trial/`)
- [ ] 部署与脚本 (`deploy/` / `scripts/`)
- [ ] 文档与 OpenAPI (`docs/`)

## 自检与验证

- [ ] `backend`: `go test ./...`、`go vet ./...`、`go build ./...`
- [ ] `frontend`: `npm test`、`npm run build`
- [ ] 如涉及接口改动，已同步 `docs/openapi.yaml` 与 `frontend/src/api/schema.d.ts`
- [ ] 确认未包含任何真实密钥、`.env` 或个人数据
