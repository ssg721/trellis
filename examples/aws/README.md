# Interface endpoint prerequisites

`interface-endpoint-prerequisites.yaml` creates a dedicated VPC with DNS enabled,
two private subnets, the `endpoints` security group (HTTPS from `10.77.0.0/16`),
and the private hosted zone `trellis.internal`. Subnets use the VPC's local-only
default route table. There is no internet gateway or NAT gateway.

Deployed stack: `trellis-interface-endpoint-prerequisites` in account
`634781127708`, region `us-east-1`, using profile `634781127708_AccountUser`.

Use these values with `templates/interface-endpoint.yaml`:

```json
{
  "account": "634781127708",
  "region": "us-east-1",
  "service_name": "com.amazonaws.us-east-1.sqs",
  "dns_name": "sqs",
  "zone_name": "trellis.internal",
  "subnet_name": "trellis-private",
  "security_groups": ["endpoints"]
}
```

These are the network inputs, not a complete intent request. Version 4 also
requires your values for `environment`, `business_unit`, `tenant`,
`orgId`, and `endpoint_type`. The submitting team must be allowed to target
this account and region in Trellis.

Trellis creates the interface endpoint and DNS alias. They are deliberately
absent from this stack so Trellis can manage their lifecycle. The SQS service
was verified to support both subnet availability zones. Interface endpoint
charges start when Trellis creates it; the private hosted zone has its own
Route 53 charges. Clients need network connectivity into this VPC to use the
endpoint and resolve its private DNS.

Inspect the deployment and resource IDs:

```bash
aws cloudformation describe-stacks \
  --stack-name trellis-interface-endpoint-prerequisites \
  --profile 634781127708_AccountUser --region us-east-1 \
  --query 'Stacks[0].{Status:StackStatus,Outputs:Outputs}'
```

To remove the prerequisites after deleting all Trellis intents using them:

```bash
aws cloudformation delete-stack \
  --stack-name trellis-interface-endpoint-prerequisites \
  --profile 634781127708_AccountUser --region us-east-1
```
