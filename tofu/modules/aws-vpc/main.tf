variable "target" {
  description = "An isolated VPC scope, its explicit AWS region and IPv4 network, and whether its placement requires CA-QC."
  type = object({
    scope         = string
    region        = string
    ipv4_cidr     = string
    require_ca_qc = optional(bool, false)
  })
  nullable = false

  validation {
    condition = try(
      can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", var.target.scope)) &&
      can(regex("^[a-z]{2}(-[a-z]+)+-[0-9]+$", var.target.region)) &&
      can(cidrnetmask(var.target.ipv4_cidr)) &&
      (!var.target.require_ca_qc || var.target.region == "ca-central-1"), false
    )
    error_message = "Pass a named AWS VPC scope, an explicit region and an IPv4 CIDR. CA-QC requires ca-central-1."
  }
}

variable "subnets" {
  description = "Subnet declarations keyed by regional availability zone. AWS supplies the VPC IPv6 /56, and each unique ipv6_index selects one /64."
  type        = map(object({ ipv4_cidr = string, ipv6_index = number }))
  nullable    = false

  validation {
    condition = try(
      length(var.subnets) > 0 &&
      alltrue([for zone, subnet in var.subnets :
        startswith(zone, var.target.region) && can(regex("^[a-z]$", trimprefix(zone, var.target.region))) &&
        can(cidrnetmask(subnet.ipv4_cidr)) && can(cidrsubnet("2001:db8::/56", 8, subnet.ipv6_index))
      ]) &&
      length(distinct([for subnet in values(var.subnets) : subnet.ipv6_index])) == length(var.subnets), false
    )
    error_message = "Declare at least one subnet in the selected region, with a valid IPv4 CIDR and a unique IPv6 /64 index (0–255)."
  }
}

variable "prefixes" {
  description = "Explicit IPv4/IPv6 CIDRs per underlay flow. Supply kubespan_ingress, kubespan_egress, dns, ntp and https. Only the gateway and serving groups receive gateway_ingress and tunnel respectively."
  type        = map(set(string))
  nullable    = false

  validation {
    condition = try(
      length(setsubtract(toset(keys(var.prefixes)), toset(keys(local.flows)))) == 0 &&
      alltrue([for flow, policy in local.flows : !policy.required || length(lookup(var.prefixes, flow, toset([]))) > 0]) &&
      alltrue([for cidr in flatten([for prefixes in values(var.prefixes) : tolist(prefixes)]) :
        can(cidrhost(cidr, 0))
      ]), false
    )
    error_message = "Specify CIDRs for the required KubeSpan, DNS, NTP and HTTPS flows. Gateway ingress and Cloudflare Tunnel egress are the only optional flows."
  }
}

locals {
  flows = {
    kubespan_ingress = { group = "transport", ingress = true, required = true, port = 51820, protocols = ["udp"] }
    kubespan_egress  = { group = "transport", ingress = false, required = true, port = 51820, protocols = ["udp"] }
    dns              = { group = "transport", ingress = false, required = true, port = 53, protocols = ["tcp", "udp"] }
    ntp              = { group = "transport", ingress = false, required = true, port = 123, protocols = ["udp"] }
    https            = { group = "transport", ingress = false, required = true, port = 443, protocols = ["tcp"] }
    gateway_ingress  = { group = "gateway", ingress = true, required = false, port = 41641, protocols = ["udp"] }
    tunnel           = { group = "serving", ingress = false, required = false, port = 7844, protocols = ["tcp", "udp"] }
  }
  security_groups = toset(concat(["transport"], [
    for flow, policy in local.flows : policy.group if !policy.required && length(lookup(var.prefixes, flow, toset([]))) > 0
  ]))
  rules = {
    for rule in flatten([
      for flow, policy in local.flows : [
        for pair in setproduct(policy.protocols, lookup(var.prefixes, flow, toset([]))) : {
          group    = policy.group
          ingress  = policy.ingress
          protocol = pair[0]
          port     = policy.port
          cidr     = pair[1]
        }
      ]
    ]) : "${rule.group}/${rule.ingress}/${rule.protocol}/${rule.port}/${rule.cidr}" => rule
  }
}

resource "aws_vpc" "scope" {
  region                           = var.target.region
  cidr_block                       = var.target.ipv4_cidr
  assign_generated_ipv6_cidr_block = true
  enable_dns_support               = true
  enable_dns_hostnames             = true
  tags                             = { Name = var.target.scope }
}

resource "aws_subnet" "zone" {
  for_each                        = var.subnets
  region                          = var.target.region
  availability_zone               = each.key
  vpc_id                          = aws_vpc.scope.id
  cidr_block                      = each.value.ipv4_cidr
  ipv6_cidr_block                 = cidrsubnet(aws_vpc.scope.ipv6_cidr_block, 8, each.value.ipv6_index)
  map_public_ip_on_launch         = true
  assign_ipv6_address_on_creation = true
  tags                            = { Name = "${var.target.scope}-${each.key}" }
}

resource "aws_internet_gateway" "scope" {
  region = var.target.region
  vpc_id = aws_vpc.scope.id
}

resource "aws_route_table" "public" {
  region = var.target.region
  vpc_id = aws_vpc.scope.id
}

resource "aws_route" "internet" {
  for_each                    = toset(["0.0.0.0/0", "::/0"])
  region                      = var.target.region
  route_table_id              = aws_route_table.public.id
  gateway_id                  = aws_internet_gateway.scope.id
  destination_cidr_block      = each.key == "0.0.0.0/0" ? each.key : null
  destination_ipv6_cidr_block = each.key == "::/0" ? each.key : null
}

resource "aws_route_table_association" "zone" {
  for_each       = aws_subnet.zone
  region         = var.target.region
  subnet_id      = each.value.id
  route_table_id = aws_route_table.public.id
}

resource "aws_default_security_group" "closed" {
  region  = var.target.region
  vpc_id  = aws_vpc.scope.id
  ingress = []
  egress  = []
}

resource "aws_security_group" "scope" {
  for_each = local.security_groups
  region   = var.target.region
  name     = "${var.target.scope}-${each.key}"
  vpc_id   = aws_vpc.scope.id
}

resource "aws_vpc_security_group_ingress_rule" "scope" {
  for_each          = { for key, rule in local.rules : key => rule if rule.ingress }
  region            = var.target.region
  security_group_id = aws_security_group.scope[each.value.group].id
  ip_protocol       = each.value.protocol
  from_port         = each.value.port
  to_port           = each.value.port
  cidr_ipv4         = strcontains(each.value.cidr, ":") ? null : each.value.cidr
  cidr_ipv6         = strcontains(each.value.cidr, ":") ? each.value.cidr : null
}

resource "aws_vpc_security_group_egress_rule" "scope" {
  for_each          = { for key, rule in local.rules : key => rule if !rule.ingress }
  region            = var.target.region
  security_group_id = aws_security_group.scope[each.value.group].id
  ip_protocol       = each.value.protocol
  from_port         = each.value.port
  to_port           = each.value.port
  cidr_ipv4         = strcontains(each.value.cidr, ":") ? null : each.value.cidr
  cidr_ipv6         = strcontains(each.value.cidr, ":") ? each.value.cidr : null
}

output "network" {
  description = "Scoped VPC, subnet and security group identities for the AWS Talos pools, ready after routes and underlay rules."
  value = {
    scope  = var.target.scope
    region = var.target.region
    vpc_id = aws_vpc.scope.id
    subnets = { for zone, subnet in aws_subnet.zone : zone => {
      id        = subnet.id
      ipv4_cidr = subnet.cidr_block
      ipv6_cidr = subnet.ipv6_cidr_block
    } }
    security_groups = { for role, group in aws_security_group.scope : role => group.id }
  }
  depends_on = [
    aws_default_security_group.closed,
    aws_route.internet,
    aws_route_table_association.zone,
    aws_vpc_security_group_ingress_rule.scope,
    aws_vpc_security_group_egress_rule.scope,
  ]
}
