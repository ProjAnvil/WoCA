# Deployment inputs. Everything address-shaped is derived in compute.tf;
# this file only carries what the operator actually chooses.

# ── profiles ────────────────────────────────────────────────────────────────
# One tree, one state, two composable profiles:
#   enable_full        (default true)  — the five-zone EE reference stack
#   enable_edgebridge  (default false) — the remote-bridge lab: an edge
#                                        control-plane host + a NAT-hidden
#                                        bridge host (edgebridge.tf)
# The shared substrate (VPC, zones, IGW/NAT, NACL matrix, ECR) is always
# created; instances/NLB are per-profile. The lab profile is a throwaway
# (apply → provision → smoke → destroy).

variable "enable_full" {
  type        = bool
  default     = true
  description = "Create the five-zone EE node set (instances, ENIs, data volumes, NLB)."
}

variable "enable_edgebridge" {
  type        = bool
  default     = false
  description = "Create the remote-bridge lab pair: an edge host in the dmz (EIP, published edge port) + a bridge host in the infra zone (NAT-routed, inboundless)."
}

variable "region" {
  type        = string
  default     = "ap-southeast-2"
  description = "AWS region for the whole stack (single region, single AZ). The current org SCP denies EC2 outside ap-southeast-2 / ap-east-1."
}

variable "availability_zone" {
  type        = string
  default     = "ap-southeast-2a"
  description = "Single-AZ placement for v1 (multi-AZ is a later profile)."
}

variable "arch" {
  type        = string
  default     = "arm64"
  description = "Instance architecture: arm64 (graviton) or x86_64. The ECR images must match."
}

variable "instance_type" {
  type        = string
  default     = "t4g.medium"
  description = "Instance type for every zone node (v1 keeps one size)."
}

variable "key_name" {
  type        = string
  default     = ""
  description = "EC2 key pair for node SSH (admin_cidr gates access). Empty = terraform generates an ephemeral pair (edgebridge.tf) and drops the private key in .tfkeys/ (gitignored) — the turnkey path for throwaway stacks."
}

# ── edgebridge lab (see edgebridge.tf) ──────────────────────────────────────

variable "edgebridge_edge_instance_type" {
  type        = string
  default     = "t4g.medium"
  description = "Edge/control-plane host: pg + nacos + 5 woca roles — 4 GB is the comfortable floor."
}

variable "edgebridge_bridge_instance_type" {
  type        = string
  default     = "t4g.small"
  description = "Bridge host: one woca-bridge container."
}

variable "edgebridge_port" {
  type        = number
  default     = 8443
  description = "Published edge port on the edge host (docker-compose.edge.yml EDGE_PUBLIC_PORT; dev posture is plain HTTP)."
}

variable "edgebridge_ssh_open" {
  type        = bool
  default     = false
  description = "Open the lab hosts' SSH (22) to the internet instead of admin_cidr only. Dev posture for throwaway stacks behind rotating proxy exits (key-only auth, ephemeral key pair)."
}

variable "admin_cidr" {
  type        = string
  description = "CIDR allowed to SSH into nodes (e.g. your office range). No default: it must be a conscious choice."
}

variable "app_count" {
  type        = string # kept as string; validated 1..2
  default     = "1"
  description = "App-zone nodes. v1 maximum 2 — scaling beyond needs the shared sessions volume (EFS/NFS, gap-report P1)."
}

variable "woca_version" {
  type        = string
  default     = "local"
  description = "woca image tag from the release chain (P0-1); every woca image is pinned to it."
}

variable "registry" {
  type        = string
  default     = ""
  description = "ECCR registry base (account.dkr.ecr.region.amazonaws.com). Empty = third-party images pull from Docker Hub via NAT and woca images must be baked in (not supported in v1) — set it."
}

variable "dict_variant" {
  type        = string
  default     = "zh"
  description = "ladym CJK dictionary variant baked into the image (zh|zh_s|zh_t|jp) — informational for the ladym images push."
}

variable "allow_dmz_egress" {
  type        = bool
  default     = false
  description = "DMZ egress switch. false (default): the dmz SG allows VPC-only egress — enterprise DMZ posture; gateway images must reach the node some other way (scp/docker load). true: opens SG egress to the internet for first-boot pulls — lock it back after. (Routing-wise the dmz always rides the IGW; the posture is enforced here at the SG.)"
}

variable "console_user" {
  type        = string
  default     = ""
  description = "Ops/config console login (WOCA_CONSOLE_USER). Empty = open console (dev posture — set both for production)."
}

variable "console_password" {
  type        = string
  default     = ""
  description = "Ops/config console password. Empty = generated (see outputs, sensitive)."
}

# ── data-plane passwords: generated when not provided ─────────────────────

variable "woca_pg_password" {
  type        = string
  default     = ""
  description = "woca OLTP PostgreSQL password. Empty = generated."
}

variable "woca_pg_repl_password" {
  type        = string
  default     = ""
  description = "PG streaming-replication password. Empty = generated."
}

variable "ladym_pg_password" {
  type        = string
  default     = ""
  description = "ladyM PostgreSQL password. Empty = generated."
}

variable "data_volume_gb" {
  type        = number
  default     = 50
  description = "EBS volume size for the data and memory nodes (PG data)."
}

# ── Langfuse (LLM tracing, infra node): generated when not provided ────────

variable "langfuse_pg_password" {
  type        = string
  default     = ""
  description = "Langfuse PostgreSQL password. Empty = generated."
}

variable "langfuse_clickhouse_password" {
  type        = string
  default     = ""
  description = "Langfuse ClickHouse password. Empty = generated."
}

variable "langfuse_redis_auth" {
  type        = string
  default     = ""
  description = "Langfuse Redis requirepass. Empty = generated."
}

variable "langfuse_minio_root_password" {
  type        = string
  default     = ""
  description = "Langfuse MinIO root password. Empty = generated."
}

variable "langfuse_nextauth_secret" {
  type        = string
  default     = ""
  description = "Langfuse NEXTAUTH_SECRET. Empty = generated."
}

variable "langfuse_salt" {
  type        = string
  default     = ""
  description = "Langfuse SALT. Empty = generated."
}

variable "langfuse_admin_password" {
  type        = string
  default     = ""
  description = "Langfuse bootstrap admin sign-in password (admin@woca.local). Empty = generated (see outputs)."
}

variable "langfuse_otlp_auth" {
  type        = string
  default     = ""
  description = "The collector's Langfuse OTLP Authorization header ('Basic ' + base64(pk:sk)). Default matches the seeded pk-lf-woca-local/sk-lf-woca-local pair; override it together with the key pair env on the infra node (printf 'pk:sk' | base64)."
}
