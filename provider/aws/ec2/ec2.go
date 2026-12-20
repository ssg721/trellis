// Package ec2 is what the provider does with EC2's own API: finding subnets
// and security groups. It only reads. EC2 resources are made through Cloud
// Control (package cloudcontrol).
package ec2

// The resource types this package knows.
const (
	Subnet        = "AWS::EC2::Subnet"
	SecurityGroup = "AWS::EC2::SecurityGroup"
	VPCEndpoint   = "AWS::EC2::VPCEndpoint"
)
