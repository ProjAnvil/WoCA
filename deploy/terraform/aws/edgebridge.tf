# The remote-bridge lab (profile: enable_edgebridge, default off).
#
# Product scenario v1.5 §6.3 on real cloud topology, reusing the shared
# five-zone substrate instead of a second stack:
#
#   edge host    — dmz zone (public side), stable EIP, published
#                  :edgebridge_port. Runs docker-compose.edge.yml
#                  (pg + nacos + server + ops + config + edge): the
#                  bridge product's control plane, the "VPS side".
#   bridge host  — infra zone (private, NAT-routed), NO public address,
#                  zero service ingress. Runs docker-compose.edge-bridge.yml
#                  and enrolls outbound against the edge EIP — the "home
#                  bridge behind NAT" side.
#
# The lab rides the shared substrate: infra is already a NAT-routed
# private zone (the home-NAT stand-in) and dmz already carries the IGW
# route + NAT gateway placement. Only the pair of hosts, their SGs, and
# one extra dmz NACL rule (the published edge port) are lab-specific.
#
# Throwaway by design: `run.sh up → test → down` provisions, smokes, and
# destroys. Deployment artifacts go over SSH from deploy/cloud/bin —
# terraform owns the infrastructure, the generic scripts own the payload.

locals {
  lab_name = "${local.name}-edgebridge"

  # Empty var.key_name = generate one ephemeral pair for the whole tree
  # (five-zone nodes resolve the same way in compute.tf).
  generated_key_name = try(aws_key_pair.generated[0].key_name, "")
  effective_key_name = coalesce(var.key_name, local.generated_key_name)
}

# ── ephemeral SSH key pair (only when var.key_name is unset) ────────────────
resource "tls_private_key" "generated" {
  count = var.key_name == "" ? 1 : 0

  algorithm = "ED25519"
}

resource "aws_key_pair" "generated" {
  count = var.key_name == "" ? 1 : 0

  key_name   = "${local.lab_name}-ssh"
  public_key = tls_private_key.generated[0].public_key_openssh
  tags       = { Name = "${local.lab_name}-ssh" }
}

resource "local_sensitive_file" "ssh_key" {
  count = var.key_name == "" ? 1 : 0

  # abspath: path.module renders as "." in a root module, and the run.sh
  # consumers invoke ssh from the repo root.
  filename        = abspath("${path.module}/.tfkeys/${local.lab_name}.key")
  content         = tls_private_key.generated[0].private_key_openssh
  file_permission = "0600"
}

# ── lab credentials (own generators, decoupled from the five-zone set) ──────
resource "random_password" "edgebridge_pg" {
  count = var.enable_edgebridge ? 1 : 0

  length  = 24
  special = false # URL-embedded DSN
}

resource "random_password" "edgebridge_console" {
  count = var.enable_edgebridge ? 1 : 0

  length  = 16
  special = false
}

resource "random_pet" "edgebridge_console_user" {
  count = var.enable_edgebridge ? 1 : 0

  separator = ""
  length    = 2
}

# ── security groups ─────────────────────────────────────────────────────────
# Edge host: SSH from the admin CIDR + the published edge port from
# everywhere (the access point IS the product's public entry). The ops
# console stays on the host loopback — reached only through the SSH
# tunnel deploy/cloud/bin/mint.sh opens.
resource "aws_security_group" "edgebridge_edge" {
  count = var.enable_edgebridge ? 1 : 0

  name   = "${local.lab_name}-edge"
  vpc_id = aws_vpc.this.id

  ingress {
    description = "admin ssh"
    from_port   = 22
    to_port     = 22
    protocol    = "tcp"
    cidr_blocks = [var.admin_cidr]
  }

  ingress {
    description = "published edge entry (plain HTTP, dev posture)"
    from_port   = var.edgebridge_port
    to_port     = var.edgebridge_port
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    description = "all outbound (image pulls, tunnel dials)"
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = { Name = "${local.lab_name}-edge" }
}

# Bridge host: NO service ingress. SSH from the admin CIDR and from the
# edge host (the ssh -J jump the harness uses). Everything else is
# bridge-initiated outbound through the NAT gateway.
resource "aws_security_group" "edgebridge_bridge" {
  count = var.enable_edgebridge ? 1 : 0

  name   = "${local.lab_name}-bridge"
  vpc_id = aws_vpc.this.id

  ingress {
    description = "admin ssh"
    from_port   = 22
    to_port     = 22
    protocol    = "tcp"
    cidr_blocks = [var.admin_cidr]
  }

  ingress {
    description     = "harness ssh jump from the edge host"
    from_port       = 22
    to_port         = 22
    protocol        = "tcp"
    security_groups = [aws_security_group.edgebridge_edge[0].id]
  }

  egress {
    description = "all outbound (edge dials, docker pulls via NAT)"
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = { Name = "${local.lab_name}-bridge" }
}

# The dmz NACL admits the published service ports from the internet for
# the five-zone set (network.tf dmz_public_in); the lab's edge port joins
# the same posture when the profile is on.
resource "aws_network_acl_rule" "dmz_edgebridge_public_in" {
  count = var.enable_edgebridge ? 1 : 0

  network_acl_id = aws_network_acl.zone["dmz"].id
  rule_number    = 250
  egress         = false
  protocol       = "tcp"
  from_port      = var.edgebridge_port
  to_port        = var.edgebridge_port
  rule_action    = "allow"
  cidr_block     = "0.0.0.0/0"
}

# The harness jumps to the bridge host through the edge host (ssh -J):
# that connection enters the infra zone from the dmz subnet, which the
# five-zone NACL matrix does not admit (SSH is admin-CIDR-only there).
resource "aws_network_acl_rule" "infra_edgebridge_jump_in" {
  count = var.enable_edgebridge ? 1 : 0

  network_acl_id = aws_network_acl.zone["infra"].id
  rule_number    = 165
  egress         = false
  protocol       = "tcp"
  from_port      = 22
  to_port        = 22
  rule_action    = "allow"
  cidr_block     = local.subnets["dmz"].cidr
}

# Optional world-open SSH for the lab hosts: behind a rotating proxy exit
# the admin CIDR keeps missing; a throwaway stack with an ephemeral
# key-only pair tolerates the brute-force noise.
resource "aws_security_group_rule" "edgebridge_ssh_open" {
  for_each = var.enable_edgebridge && var.edgebridge_ssh_open ? toset(["edge", "bridge"]) : toset([])

  type              = "ingress"
  security_group_id = each.key == "edge" ? aws_security_group.edgebridge_edge[0].id : aws_security_group.edgebridge_bridge[0].id
  from_port         = 22
  to_port           = 22
  protocol          = "tcp"
  cidr_blocks       = ["0.0.0.0/0"]
  description       = "lab ssh open (edgebridge_ssh_open dev posture)"
}

resource "aws_network_acl_rule" "edgebridge_ssh_open_dmz" {
  count = var.enable_edgebridge && var.edgebridge_ssh_open ? 1 : 0

  network_acl_id = aws_network_acl.zone["dmz"].id
  rule_number    = 161
  egress         = false
  protocol       = "tcp"
  from_port      = 22
  to_port        = 22
  rule_action    = "allow"
  cidr_block     = "0.0.0.0/0"
}

resource "aws_network_acl_rule" "edgebridge_ssh_open_infra" {
  count = var.enable_edgebridge && var.edgebridge_ssh_open ? 1 : 0

  network_acl_id = aws_network_acl.zone["infra"].id
  rule_number    = 161
  egress         = false
  protocol       = "tcp"
  from_port      = 22
  to_port        = 22
  rule_action    = "allow"
  cidr_block     = "0.0.0.0/0"
}

# ── hosts ───────────────────────────────────────────────────────────────────
# cloud-init: docker engine + compose plugin only. The woca payload
# (dist packages, compose files, .env) is delivered by deploy/cloud/bin
# over SSH after boot.
#
# AL2023 carries `docker` in its own repo but NOT docker-compose-plugin,
# and its bundled buildx (0.12) is too old for `docker compose build`
# (needs >= 0.17). The ce-repo plugins install cleanly with the docker-ce
# packages excluded; buildx must additionally replace the AL-owned file
# (rpm --replacefiles). Verified recipe — keep templates/cloud-init's
# runcmd in sync.
locals {
  lab_user_data = <<-EOF
    #cloud-config
    packages:
      - docker
    runcmd:
      - dnf config-manager --add-repo https://download.docker.com/linux/centos/docker-ce.repo
      - sed -i 's/\$releasever/9/g' /etc/yum.repos.d/docker-ce.repo
      - dnf install -y --exclude=docker-buildx-plugin --exclude=docker-ce --exclude=docker-ce-cli --exclude=docker-ce-rootless-extras docker-compose-plugin
      - dnf install -y --downloadonly --downloaddir=/tmp/bx --exclude=docker-ce --exclude=docker-ce-cli --exclude=docker-ce-rootless-extras docker-buildx-plugin
      - rpm -U --replacefiles /tmp/bx/docker-buildx-plugin-*.rpm
      - systemctl enable --now docker
      - usermod -aG docker ec2-user || true
  EOF
}

resource "aws_instance" "edgebridge_edge" {
  count = var.enable_edgebridge ? 1 : 0

  ami                    = local.ami
  instance_type          = var.edgebridge_edge_instance_type
  key_name               = local.effective_key_name
  subnet_id              = aws_subnet.zone["dmz"].id
  vpc_security_group_ids = [aws_security_group.edgebridge_edge[0].id]
  availability_zone      = var.availability_zone

  root_block_device {
    volume_size = 20
    volume_type = "gp3"
    encrypted   = true
  }

  metadata_options {
    http_tokens                 = "required" # IMDSv2 only
    http_endpoint               = "enabled"
    instance_metadata_tags      = "enabled"
    http_put_response_hop_limit = 1
  }

  user_data                   = local.lab_user_data
  user_data_replace_on_change = true

  tags = { Name = "${local.lab_name}-edge" }
}

resource "aws_eip" "edgebridge_edge" {
  count = var.enable_edgebridge ? 1 : 0

  domain     = "vpc"
  instance   = aws_instance.edgebridge_edge[0].id
  depends_on = [aws_internet_gateway.this]
  tags       = { Name = "${local.lab_name}-edge" }
}

resource "aws_instance" "edgebridge_bridge" {
  count = var.enable_edgebridge ? 1 : 0

  ami                    = local.ami
  instance_type          = var.edgebridge_bridge_instance_type
  key_name               = local.effective_key_name
  subnet_id              = aws_subnet.zone["infra"].id
  vpc_security_group_ids = [aws_security_group.edgebridge_bridge[0].id]
  availability_zone      = var.availability_zone

  root_block_device {
    volume_size = 20
    volume_type = "gp3"
    encrypted   = true
  }

  metadata_options {
    http_tokens                 = "required"
    http_endpoint               = "enabled"
    instance_metadata_tags      = "enabled"
    http_put_response_hop_limit = 1
  }

  user_data                   = local.lab_user_data
  user_data_replace_on_change = true

  tags = { Name = "${local.lab_name}-bridge" }
}

# ── outputs (empty strings when the profile is off) ─────────────────────────
output "edgebridge_edge_ip" {
  value       = var.enable_edgebridge ? aws_eip.edgebridge_edge[0].public_ip : ""
  description = "The lab edge entry (http://<ip>:edgebridge_port, enable_edgebridge profile)."
}

output "edgebridge_bridge_ip" {
  value       = var.enable_edgebridge ? aws_instance.edgebridge_bridge[0].private_ip : ""
  description = "The NAT-hidden bridge host (SSH via the edge jump)."
}

output "edgebridge_ssh_edge" {
  value       = var.enable_edgebridge ? "ssh -i ${local_sensitive_file.ssh_key[0].filename} ec2-user@${aws_eip.edgebridge_edge[0].public_ip}" : ""
  description = "Direct SSH to the edge host (generated-key path; empty = var.key_name in use)."
}

output "edgebridge_ssh_bridge" {
  value       = var.enable_edgebridge ? "ssh -i ${local_sensitive_file.ssh_key[0].filename} -J ec2-user@${aws_eip.edgebridge_edge[0].public_ip} ec2-user@${aws_instance.edgebridge_bridge[0].private_ip}" : ""
  description = "SSH to the bridge host through the edge jump."
}

output "edgebridge_ssh_key_path" {
  value = var.enable_edgebridge ? (var.key_name == "" ? local_sensitive_file.ssh_key[0].filename : "(var.key_name in use)") : ""
}

output "edgebridge_console_user" {
  value = var.enable_edgebridge ? random_pet.edgebridge_console_user[0].id : ""
}

output "edgebridge_console_password" {
  value     = var.enable_edgebridge ? random_password.edgebridge_console[0].result : ""
  sensitive = true
}

output "edgebridge_pg_password" {
  value     = var.enable_edgebridge ? random_password.edgebridge_pg[0].result : ""
  sensitive = true
}
