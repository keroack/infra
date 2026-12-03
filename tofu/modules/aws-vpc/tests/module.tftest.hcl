mock_provider "aws" {
  mock_resource "aws_vpc" {
    defaults = { id = "vpc-00000000000000001", ipv6_cidr_block = "2001:db8:1200::/56" }
  }
  mock_resource "aws_internet_gateway" {
    defaults = { id = "igw-00000000000000001" }
  }
  mock_resource "aws_route_table" {
    defaults = { id = "rtb-00000000000000001" }
  }
}

variables {
  target = { scope = "fixture", region = "ca-central-1", ipv4_cidr = "10.0.0.0/16", require_ca_qc = true }
  subnets = {
    ca-central-1a = { ipv4_cidr = "10.0.1.0/24", ipv6_index = 1 }
    ca-central-1b = { ipv4_cidr = "10.0.2.0/24", ipv6_index = 2 }
  }
  prefixes = {
    kubespan_ingress = ["192.0.2.0/24", "2001:db8:1::/64"]
    kubespan_egress  = ["192.0.2.0/24", "2001:db8:1::/64"]
    gateway_ingress  = ["198.51.100.4/32"]
    dns              = ["10.0.0.2/32", "fd00:ec2::253/128"]
    https            = ["0.0.0.0/0", "::/0"]
    ntp              = ["169.254.169.123/32"]
    tunnel           = ["203.0.113.64/26", "2001:db8:2::/64"]
  }
}

run "isolated_dual_stack_network" {
  command = apply

  override_resource {
    target = aws_subnet.zone["ca-central-1a"]
    values = { id = "subnet-00000000000000001" }
  }
  override_resource {
    target = aws_subnet.zone["ca-central-1b"]
    values = { id = "subnet-00000000000000002" }
  }
  override_resource {
    target = aws_security_group.scope["transport"]
    values = { id = "sg-00000000000000001" }
  }
  override_resource {
    target = aws_security_group.scope["gateway"]
    values = { id = "sg-00000000000000002" }
  }
  override_resource {
    target = aws_security_group.scope["serving"]
    values = { id = "sg-00000000000000003" }
  }

  assert {
    condition     = try(length(output.network.subnets) == 2 && output.network.security_groups.transport == "sg-00000000000000001", false)
    error_message = "The VPC must publish both guarded subnets and the transport security group."
  }

  assert {
    condition = aws_vpc.scope.assign_generated_ipv6_cidr_block && output.network.region == "ca-central-1" && output.network.scope == "fixture" && output.network.vpc_id == "vpc-00000000000000001" && toset([
      for subnet in values(output.network.subnets) : "${subnet.id}/${subnet.ipv6_cidr}"
      ]) == toset(["subnet-00000000000000001/2001:db8:1200:1::/64", "subnet-00000000000000002/2001:db8:1200:2::/64"]) && alltrue([
      for subnet in values(aws_subnet.zone) : subnet.vpc_id == output.network.vpc_id && subnet.map_public_ip_on_launch && subnet.assign_ipv6_address_on_creation
    ])
    error_message = "Allocate distinct IPv6 /64s alongside IPv4 in the declared regional VPC."
  }

  assert {
    condition = aws_internet_gateway.scope.vpc_id == output.network.vpc_id && alltrue([
      for association in values(aws_route_table_association.zone) : association.route_table_id == "rtb-00000000000000001"
      ]) && toset([for association in values(aws_route_table_association.zone) : association.subnet_id]) == toset([
      "subnet-00000000000000001", "subnet-00000000000000002"
      ]) && toset([
      for route in values(aws_route.internet) : "${coalesce(route.destination_cidr_block, route.destination_ipv6_cidr_block)}/${route.gateway_id}/${route.route_table_id}"
    ]) == toset(["0.0.0.0/0/igw-00000000000000001/rtb-00000000000000001", "::/0/igw-00000000000000001/rtb-00000000000000001"])
    error_message = "Both subnets must attach to the dual-stack IGW routes."
  }

  assert {
    condition = aws_default_security_group.closed.vpc_id == output.network.vpc_id && length(aws_default_security_group.closed.ingress) == 0 && length(aws_default_security_group.closed.egress) == 0 && toset([
      for rule in values(aws_vpc_security_group_ingress_rule.scope) :
      "${rule.security_group_id}/${rule.ip_protocol}/${rule.from_port}-${rule.to_port}/${coalesce(rule.cidr_ipv4, rule.cidr_ipv6)}"
      ]) == toset([
      "sg-00000000000000001/udp/51820-51820/192.0.2.0/24",
      "sg-00000000000000001/udp/51820-51820/2001:db8:1::/64",
      "sg-00000000000000002/udp/41641-41641/198.51.100.4/32",
    ])
    error_message = "The exact ingress set is KubeSpan plus the isolated gateway UDP listener, with an empty default group."
  }

  assert {
    condition = toset([
      for rule in values(aws_vpc_security_group_egress_rule.scope) :
      "${rule.security_group_id}/${rule.ip_protocol}/${rule.from_port}-${rule.to_port}/${coalesce(rule.cidr_ipv4, rule.cidr_ipv6)}"
      ]) == toset([
      "sg-00000000000000001/tcp/53-53/10.0.0.2/32",
      "sg-00000000000000001/udp/53-53/10.0.0.2/32",
      "sg-00000000000000001/tcp/53-53/fd00:ec2::253/128",
      "sg-00000000000000001/udp/53-53/fd00:ec2::253/128",
      "sg-00000000000000001/udp/123-123/169.254.169.123/32",
      "sg-00000000000000001/tcp/443-443/0.0.0.0/0",
      "sg-00000000000000001/tcp/443-443/::/0",
      "sg-00000000000000001/udp/51820-51820/192.0.2.0/24",
      "sg-00000000000000001/udp/51820-51820/2001:db8:1::/64",
      "sg-00000000000000003/tcp/7844-7844/203.0.113.64/26",
      "sg-00000000000000003/udp/7844-7844/203.0.113.64/26",
      "sg-00000000000000003/tcp/7844-7844/2001:db8:2::/64",
      "sg-00000000000000003/udp/7844-7844/2001:db8:2::/64",
    ])
    error_message = "Permit only the scoped transport egress and the independently selected serving Tunnel ports."
  }
}

run "refuses_unapproved_jurisdiction" {
  command = plan
  variables {
    target = { scope = "fixture", region = "us-east-1", ipv4_cidr = "10.0.0.0/16", require_ca_qc = true }
    subnets = {
      us-east-1a = { ipv4_cidr = "10.0.1.0/24", ipv6_index = 1 }
    }
  }
  expect_failures = [var.target]
}

run "refuses_duplicate_v6_indices" {
  command = plan
  variables {
    subnets = {
      ca-central-1a = { ipv4_cidr = "10.0.1.0/24", ipv6_index = 1 }
      ca-central-1b = { ipv4_cidr = "10.0.2.0/24", ipv6_index = 1 }
    }
  }
  expect_failures = [var.subnets]
}

run "refuses_undeclared_public_api_flow" {
  command = plan
  variables {
    prefixes = {
      kubespan_ingress = ["192.0.2.0/24"]
      kubespan_egress  = ["192.0.2.0/24"]
      dns              = ["10.0.0.2/32"]
      https            = ["0.0.0.0/0"]
      ntp              = ["169.254.169.123/32"]
      talos_ingress    = ["0.0.0.0/0", "::/0"]
    }
  }
  expect_failures = [var.prefixes]
}

run "refuses_bare_zone_suffix" {
  command = plan
  variables {
    subnets = { a = { ipv4_cidr = "10.0.1.0/24", ipv6_index = 1 } }
  }
  expect_failures = [var.subnets]
}
