# Terraform 与本仓的 AWS 架构——讲解文档

面向第一次接触 Terraform 的读者，按本目录（`deploy/terraform/aws`）的
真实代码讲，不铺通用教程的地毯。读完能看懂这套架构的每一个文件、
理解剖面（profile）机制、独立跑通
`make cloud-aws-up → cloud-aws-test → cloud-aws-down`，并知道销毁时
到底删掉了什么。

---

## 一、Terraform 的心智模型

Terraform 是声明式的基础设施即代码（IaC）工具：你用 HCL 语言描述
**期望的最终状态**（"我要一个 VPC、两台虚机"），而不是到达那里的
步骤。三个动词构成完整工作流：

| 命令 | 作用 |
|---|---|
| `terraform plan` | 把期望状态与**当前状态**做 diff，列出将要创建/修改/销毁的资源，不实际执行 |
| `terraform apply` | 按 plan 实际调用云 API 创建/修改资源 |
| `terraform destroy` | 把这个目录下 terraform 管理的资源**全部删除** |

**state（状态文件，`terraform.tfstate`）是核心**：terraform 靠它记住
"哪些资源是我建的、它们的 ID 是什么"。apply 之后云上资源和 state 一一
对应；destroy 就是照着 state 把每个资源删掉。所以：

- state 丢了，terraform 就"不认识"云上那些资源，destroy 不了（只能
  手动去控制台清）；
- state 里有明文密钥（本栈生成的密码就在里面），它已被 gitignore，
  永远不要提交。

一个目录 = 一个 root module = 一个 state。本目录就是 woca 在 AWS 的
**唯一** terraform 架构：五区制 EE 参考部署与 remote-bridge 实验剖面
共居一棵树、一个 state，靠变量剖面组合（见 §三）。

## 二、六种核心块，全部能在本目录找到

```hcl
provider "aws" {            # ① provider：对接哪家云、哪个区
  region = var.region
}

variable "admin_cidr" {     # ② variable：外部输入，没有默认值 = 必填
  type        = string
  description = "CIDR allowed to SSH into the nodes…"
}

resource "aws_vpc" "this" { # ③ resource：要创建的真实资源
  cidr_block = "10.50.0.0/16"
}

data "aws_ssm_parameter" "al2023" {   # ④ data：只读查询已存在的东西
  name = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64"
}

locals {                    # ⑤ locals：派生值，纯函数式拼接
  name = "woca-private"
}

output "nlb_dns" {          # ⑥ output：apply 后暴露给外部脚本读
  value = var.enable_full ? aws_lb.dmz[0].dns_name : ""
}
```

引用语法：`资源类型.资源名.属性`（如 `aws_subnet.zone["dmz"].id`）。
Terraform 从这些引用自动推资源依赖图，按拓扑序创建——比如 EIP 依赖
实例，实例依赖子网和密钥对，不用手写顺序。

## 三、一棵树，两个剖面

历史上这里曾有两个独立 terraform 目录（五区制全量栈 + edge/bridge
实验栈），网络原语各建一套。现已合并：**共享层无条件创建，运行时
资源按剖面门控**，一个 state。

| 变量 | 默认 | 内容 |
|---|---|---|
| `enable_full` | `true` | 五区制 EE 全量微服务：6-7 台区节点 + ENI 腿 + 数据卷 + NLB（`compute.tf` / `nlb.tf` / `stack.tf` 渲染的 compose 子集） |
| `enable_edgebridge` | `false` | remote-bridge 实验对：edge 控制面主机（dmz，EIP，发布 :8443）+ NAT 后 bridge 主机（`edgebridge.tf`） |

- 两剖面可叠加（完整形态：EE 核心 + bridge 面）。
- 共享层（`network.tf` / `security.tf` / `ecr.tf`）：VPC 10.50/16、
  五个子网、IGW、NAT 网关、NACL 隔离矩阵、每区 SG、ECR 仓库——
  剖面关掉时它们仍在（架构的"地"，静态且便宜）。
- 门控写法是 `for_each`/`count` 三元：`for_each = toset(var.enable_full ? local.active_nodes : [])`——剖面关=资源数为零，plan/destroy 语义完整。
- 实验剖面（`enable_full=false enable_edgebridge=true`）只是两个布尔，
  不需要第二个 state 或第二套文件。

## 四、五区制（enable_full）

设计 §4/§5.3/§6.3 的 AWS 参考：compose 五网络（dmz/app/data/infra/
mgmt）一比一映射为子网，`docker-compose.full.yml` 的 DOCKER-USER 隔离
矩阵翻译成 NACL（`network.tf` 头注释有完整对照）。角色镜像从 ECR 拉
（`ecr.tf`，apply 前先 push，tag=`var.woca_version`）；compose 子集、
nginx 配置、pg init 脚本由 `stack.tf` 的 `templatefile` 渲染进每台节点
的 cloud-init。细节见 [README.md](README.md)。

## 五、remote-bridge 实验剖面（enable_edgebridge）

woca 的 remote bridge 产品形态（设计 v1.5 §6.3）：**edge 接入点在公网
（VPS 侧），bridge 藏在家庭/公司 NAT 后，只出站、不入站**。本地
`make edge-up / edge-bridge` 用 docker 网络模拟；本剖面把它变成真实
云拓扑，且**复用五区的地**：

```
                    互联网
                      │
        ┌─────────────▼───────────────┐
        │ edge 主机（dmz 区 + EIP）     │ ← "VPS 侧"
        │ docker-compose.edge.yml     │
        │ pg+nacos+server+ops+        │
        │ config+edge，发布 :8443      │
        │ 控制台只绑 127.0.0.1         │
        └───────┬─────────────────────┘
           infra │私网（ssh -j 跳板）
        ┌───────▼─────────────────────┐
        │ bridge 主机（infra 区）       │ ← "家庭 NAT 后侧"
        │ 无公网地址，出站走 NAT 网关    │
        │ docker-compose.edge-        │
        │ bridge.yml，EDGE_URL 指向    │
        │ edge 的 EIP:8443             │
        └─────────────────────────────┘
```

落位理由：infra 区本来就是 NAT-routed 私网段（家庭 NAT 的等价物），
dmz 区本来就有 IGW 路由和 NAT 网关——实验剖面只需两台主机、两个 SG、
一条 dmz NACL 放行 8443（`edgebridge.tf`）。

凭据生成：`var.key_name` 为空时 terraform 生成一次性 SSH 密钥对
（`tls_private_key` + `aws_key_pair`，私钥落 `.tfkeys/`，gitignored）；
实验自己的 pg 密码与控制台账密由 `random_password`/`random_pet` 生成，
输出为 sensitive。

## 六、Terraform 管基础设施，脚本管部署物

本仓的纪律是**部署物直接手写、与事实源一一对应**，不做生成器。
职责切在 SSH 这条线上：

- `deploy/terraform/aws/`（terraform）：网络、虚机、密钥、密码。
  apply 完得到装好 docker 的机器和一组凭据，别的什么都不做。
- `deploy/cloud/bin/`（云无关脚本，换云/裸 VPS 可复用）：
  - `provision-edge.sh`：rsync `build/dist` 角色包 + compose 文件上机，
    写远端 `.env`，`docker compose up -d --build`；
  - `mint.sh`：SSH 隧道到 edge 主机 127.0.0.1:9091 控制台，console
    login → 签发一次性 enrollment token + 租户 key；
  - `provision-bridge.sh`：送 bridge 载荷，`.env` 带 `EDGE_URL`+token，
    首启自动注册；
  - `smoke.sh`：端到端断言（见下）；
  - `teardown.sh`：两台机 compose down。
- `deploy/terraform/aws/run.sh`：编排 up / test / down / outputs 四阶段，
  Makefile 的 `cloud-aws-*` 目标是它的别名。

为什么不把部署塞进 terraform（provisioner）？mint 需要**在 edge 健康
之后、bridge 启动之前**插入一次外部交互（签发 token），terraform 的
资源图不适合表达跨系统的中途动作。

## 七、跑一遍：命令与预期

```sh
make cloud-aws-up     # terraform apply(lab 剖面) + 出包 + 起控制面 + mint + 起 bridge
make cloud-aws-test   # 冒烟链（下述五个断言）
make cloud-aws-outputs
make cloud-aws-down   # compose down + terraform destroy(lab 剖面)，资源清零
```

`up` 产出的东西：

- `deploy/terraform/aws/.tfkeys/*.key`——本次栈生命周期的 SSH 私钥；
- `deploy/cloud/.secrets/{enroll.token,tenant.key}`——注册令牌与租户
  key（down 时删）；
- 控制台账密在 terraform output（`edgebridge_console_user` /
  `edgebridge_console_password`，后者 sensitive 要 `-raw` 单取）。

`test`（smoke.sh）按 netlab 企业链的同一序列断言，从 docker 网络换成
真实公网：

| 断言 | 含义 |
|---|---|
| P1 `GET :8443/api/health` = 200 | edge 发布入口活着 |
| P5 `GET :8443/api/edge/bridges` 有 `live:true` | bridge 已从 NAT 后完成出站注册并在线 |
| P4 `GET :8443/` 返回 HTML | SPA 本体经隧道从 bridge 回源 |
| P2 `POST /api/auth/login`（租户 key）= 200 + token | 登录：bridge 应答、核心校验 |
| P7 `GET /api/sessions`（cookie）= 200 | 一条完整的隧道内业务调用 |

## 八、成本与销毁语义

按 ap-southeast-2（Sydney）量级估算（lab 剖面，小时级存续）：

| 项 | 单价量级 |
|---|---|
| NAT 网关 | ~$0.055/小时（**空转也计费**，另有 ~$0.055/GB 处理费） |
| t4g.medium / t4g.small | ~$0.02 / ~$0.012 每小时 |
| EIP（绑定中） | 免费 |
| 合计 | ≈ $0.09/小时 量级；跑两小时不到 $0.2 |

五区剖面（enable_full）是 6-7 台实例 + NLB，量级 ≈ $0.2/小时起，
且 apply 前要 push ECR 镜像。

`terraform destroy` 删掉 state 里登记的全部资源。跑 lab 剖面时 destroy
带同样的 `-var enable_full=false -var enable_edgebridge=true`（run.sh
已带）。注意 NAT 网关这类资源**停止没有意义，只有删除才停止计费**——
测完必须跑 `cloud-aws-down`。验证：`aws ec2 describe-vpcs` 里
`woca-private` 应已消失。

## 九、常见问题

- **plan 显示要改/删我没想到的资源**：先看是不是 state 漂移（有人在
  控制台手动动过资源）。`terraform plan` 永远先看，再 apply。
- **SSH 连不上**：admin_cidr 是必填变量，run.sh 默认取本机当前出口 IP
  （`checkip.amazonaws.com`）/32；换网络要重新 apply 或手动指定
  `ADMIN_CIDR=…/32`。bridge 主机在私网，必须 `ssh -J` 经 edge 跳。
- **apply 报 SCP / UnauthorizedOperation**：本组织的服务控制策略
  （SCP）拒绝 ap-southeast-2 / ap-east-1 之外的 EC2 操作，换区无解
  （默认 region 已是 ap-southeast-2）。
- **state 灾难性损坏/丢失**：lab 是短命栈，直接控制台手删即可；五区
  栈请先配 remote backend（versions.tf 里有注释好的 s3 backend 块）。

## 十、参考资料

- Terraform 语言（resource/variable/output/local 语法）：
  <https://developer.hashicorp.com/terraform/language>
- CLI 命令（init/plan/apply/destroy/state）：
  <https://developer.hashicorp.com/terraform/cli/commands>
- State 机制：<https://developer.hashicorp.com/terraform/language/state>
- AWS provider 资源文档（本栈用到的都有专页）：
  [aws_vpc](https://registry.terraform.io/providers/hashicorp/aws/latest/docs/resources/vpc) ·
  [aws_subnet](https://registry.terraform.io/providers/hashicorp/aws/latest/docs/resources/subnet) ·
  [aws_nat_gateway](https://registry.terraform.io/providers/hashicorp/aws/latest/docs/resources/nat_gateway) ·
  [aws_instance](https://registry.terraform.io/providers/hashicorp/aws/latest/docs/resources/instance) ·
  [aws_security_group](https://registry.terraform.io/providers/hashicorp/aws/latest/docs/resources/security_group) ·
  [aws_key_pair](https://registry.terraform.io/providers/hashicorp/aws/latest/docs/resources/key_pair)
- 实例里 `vpc_security_group_ids` 与旧 `security_groups` 参数的坑
  （VPC 内必须用前者，否则实例会被无谓重建）：
  <https://github.com/hashicorp/terraform-provider-aws/issues/1445>
- NAT 网关定价（官方页选区）：<https://aws.amazon.com/vpc/pricing/>
