# deploy/cloud — 云上测试的通用脚本层

把 remote bridge 的产品拓扑搬上真实云环境做端到端验证：
公网 edge 接入点（"VPS 侧"）+ NAT 后 bridge（"家庭侧"，只出站）。
本目录是**云无关**的通用层——所有脚本只认 SSH 主机与 HTTP 端点；
terraform 架构与编排 runbook 在 [deploy/terraform/aws](../terraform/aws)
（`edgebridge.tf` 剖面 + `run.sh`，讲解文档
[TERRAFORM.md](../terraform/aws/TERRAFORM.md)）。

```
deploy/cloud/
├── README.md           # 本文件
├── bin/                # 通用脚本（换云/裸 VPS 可复用）
│   ├── lib.sh          #   公共函数：wait_ssh / wait_http / sshx
│   ├── provision-edge.sh   # 上载荷 + 起控制面（docker-compose.edge.yml）
│   ├── mint.sh         #   SSH 隧道 → ops 控制台 → 签发 token + 租户 key
│   ├── provision-bridge.sh # 上载荷 + 起 bridge（注册走 EDGE_URL 出站）
│   ├── smoke.sh        #   P1/P4/P5/P2/P7 端到端断言
│   └── teardown.sh     #   两台机 compose down
└── .secrets/           # mint 产物（enroll.token / tenant.key，gitignored）
```

## 与其他测试层的关系

| 层 | 拓扑 | 介质 |
|---|---|---|
| `make edge-up / edge-bridge`（deploy/selfhosted） | 同上，docker 网络模拟 | 本机 docker |
| `make netlab-enterprise`（e2e/netlab） | 同上，iptables wan 隔离 | 本机 docker |
| **本栈（deploy/cloud）** | 同上，真实公网/私网/NAT | 真实云虚机 |

冒烟断言序列与 netlab 企业链一致（P1 健康康 / P5 注册在线 /
P4 SPA 回源 / P2 登录 / P7 隧道业务调用），可视为同一条链的
"真实网络版"。

## 快速开始

```sh
make cloud-aws-up      # 建栈 + 部署 + mint + bridge 注册（详见 aws/README.md）
make cloud-aws-test    # 冒烟
make cloud-aws-down    # 销毁全部云资源（必须跑，NAT 网关空转计费）
```

前置：`terraform`（≥1.6）、`aws` CLI 凭据（SCP 限区
ap-southeast-2 / ap-east-1）、`rsync`、本机 docker 不需要。
概念与机制讲解见 [TERRAFORM.md](TERRAFORM.md)。
