# provider/aws

**Makes real AWS resources.** It uses [Cloud Control](https://docs.aws.amazon.com/cloudcontrolapi/latest/userguide/what-is-cloudcontrolapi.html), AWS's one API for most resource types. So a new type needs no code here: what differs between types is read from AWS's own schema of the type. DNS records have [a handler of their own](#dns-records).

> **Status:** tested against a strict stand-in for AWS (`awstest`), with VPC endpoints, DNS records, S3 buckets and bucket policies. Not yet run against a real account.

## Try it

It makes real resources, so use a sandbox account. Trellis never asks for your keys: sign in with the AWS CLI as usual.

1. In your account, have: subnets with `private` in their Name tag, a security group, and a hosted zone.
2. Set your zone as the default of `zone_name` in `templates/interface-endpoint.yaml`. Do it before the first start: a published version can't change.
3. `AWS_PROFILE=sandbox make up-aws`, with your own profile's name.
4. Open http://localhost:8080/ and make an `interface-endpoint`. Version 4 requires the tag inputs listed below.
5. Delete the intent when you're done. `make down` stops Trellis, but leaves what it made in AWS.

**An interface endpoint costs money for every hour it exists**, in each Availability Zone.

The profile needs:

| Service | Permissions |
|---|---|
| `sts` | `GetCallerIdentity` |
| `cloudformation` | `CreateResource`, `GetResource`, `UpdateResource`, `DeleteResource`, `GetResourceRequestStatus`, `DescribeType` |
| `ec2` | `DescribeSubnets`, `DescribeSecurityGroups`, `DescribeVpcs`, `DescribeVpcEndpointServices`, `DescribeVpcEndpoints`, `CreateVpcEndpoint`, `ModifyVpcEndpoint`, `DeleteVpcEndpoints`, `CreateTags`, `DeleteTags` |
| `route53` | `ListHostedZonesByName`, `GetHostedZone`, `ListResourceRecordSets`, `ChangeResourceRecordSets`, `GetChange` |

If one is missing, the provider's log names it.

## What it does

| Call | In AWS |
|---|---|
| Create | Starts the create and answers "in progress". Asked again with the same token, AWS gives the same create, never a second one. |
| Update | Reads the resource and sends only what differs. Settings AWS filled in, and other people's tags, stay. |
| Read | Returns every property as an output, such as `Arn` |
| Delete | Deletes it. A bucket with objects in it stays, and the intent says so. |

## It only touches what is its own

Every resource it makes has the tag `trellis:node_id`.

| It finds | It does |
|---|---|
| Something with the name already, without our tag | Stops: `RESOURCE_ALREADY_EXISTS`. It never takes it over. |
| Our resource, but the tag is gone | Stops: `RESOURCE_NOT_OURS`. It won't change or delete it. |
| Credentials for another account | Stops before anything: `AWS_WRONG_ACCOUNT` |

A bucket policy can't hold tags. If one exists when Trellis wants to make it, that counts as someone else's.

## Finding what exists

A template can look up these types by name. Nothing is ever changed on them.

| Type | Ask with | Gives |
|---|---|---|
| `AWS::EC2::Subnet` | `name_contains`: a text in the Name tag, in any case. `one_per_zone` and `for_endpoint_service`: only subnets an endpoint can use | `Ids`, `VpcId`, `Names`, `AvailabilityZones` |
| `AWS::EC2::SecurityGroup` | `names`: exact group names, all of which must exist. `vpc` | `Ids`, `VpcId` |
| `AWS::Route53::HostedZone` | `name`: the exact name. `vpc`: if several zones have the name, the private one this VPC sees. `for_new_record`: stops with `DNS_NAME_TAKEN` if that name is in use, before anything is made for it | `Id`, `Name` |

- **Subnets must all be in one VPC.** If the text fits subnets in two, it stops: `SUBNETS_IN_SEVERAL_VPCS`. Use a longer text.
- **Subnets another account shares with this one** are left out: AWS allows no endpoints in them.
- **A new subnet doesn't move an endpoint.** In each zone, the subnet in use stays while it still matches.
- **Nothing found** is `blocked`, with a code that says what is missing. Trellis looks again every 30 minutes, or when you press Retry.

To add a type, see [How the code is laid out](#how-the-code-is-laid-out).

## Interface endpoints

`AWS::EC2::VPCEndpoint` goes through Cloud Control. It has two extra outputs, `DnsName` and `DnsHostedZoneId`: the endpoint's own name, in the two parts an alias record needs.

**If the service's owner must accept the connection,** the intent may stay in progress until they do.

## DNS records

`AWS::Route53::RecordSet` talks to Route 53 directly. The properties are CloudFormation's:

```yaml
record:
  type: AWS::Route53::RecordSet
  properties:
    HostedZoneId: "${vars.zone_id}"
    Name: "${vars.service}.example.com"
    Type: A
    TTL: 60
    ResourceRecords: ["10.0.0.1"]
```

**A record is known by its name.** A zone holds one record per name and type, so making it again can't make a second. DNS records have no tags, so there is no `trellis:node_id` on them.

| | |
|---|---|
| **The name is taken before the first try** | Stops: `RESOURCE_ALREADY_EXISTS`. A live record is never overwritten. |
| **A retry finds the same record** | That's what the earlier try made: done |
| **Change and delete** | Go by name. If somebody replaced the record by hand, Trellis changes or deletes theirs: without tags it can't tell. |
| **Ready** | Once every Route 53 server has the change, usually within a minute |
| **All kinds** | Alias, wildcard, weighted and the other routing policies |
| **Use `HostedZoneId`** | `HostedZoneName` is refused |
| **Changing the name or type** | Refused: `REPLACE_NOT_SUPPORTED` |

## How the code is laid out

One package per AWS service. The provider itself only signs in, picks who does the work, and classifies errors.

```
aws            Apply, Read, Delete, Lookup
├── services.go     which type goes to which package
├── cloudcontrol/   makes every type without a handler of its own
├── route53/        makes DNS records, finds hosted zones
├── ec2/            finds subnets and security groups
├── internal/       shared: error meanings, properties as JSON, lookup answers
└── awstest/        the stand-in for AWS
```

| Interface (`services.go`) | Calls | Done by |
|---|---|---|
| `handler` | `Create`, `Update`, `Read`, `Delete` | `cloudcontrol.Handler`, `route53.Records` |
| `finder` | `Find` | `ec2.Subnets`, `ec2.SecurityGroups`, `route53.Zones` |

**The rules,** checked by `TestServicesStandApart`:

- A service's package calls only its own AWS API, and never imports another service's.
- `cloudcontrol` has no code for any single type. What one type needs extra is given to it in `services.go`.

**To add a service:**

1. Make a package for it, with a `handler`, a `finder` or both. `route53` is the example. Write a `handler` only when Cloud Control doesn't cover the type.
2. List its error codes in `Codes`.
3. Add it to `connect` and `newClassifier` in `services.go`, and to `TestServicesStandApart`.
4. Test a `handler` with `providertest.Contract`.

## Several accounts

Set `TRELLIS_AWS_ROLE_ARN=arn:aws:iam::{account}:role/trellis`. The provider takes that role in the account each resource belongs to.

## When something fails

Users see a code and a plain message, never a name or an account number. AWS's own words are in the provider's log, next to the node's id: `docker compose -p trellis-aws logs provider`.

## Not supported yet

- **Changing what can only be chosen at creation**, such as an endpoint's service: `REPLACE_NOT_SUPPORTED`.
- **Secrets.** A var like `vault:…` reaches AWS as it is.
- **Types Cloud Control doesn't cover**, or whose tags aren't shown when read.

## Interface endpoint tag inputs

Version 4 declares five required string inputs under `vars`: `environment`, `business_unit`, `tenant`, `orgId`, and `endpoint_type`. Each must contain 1–256 characters. They become endpoint tags with the same names, except `endpoint_type` maps to `endpointType`. The common tags are declared once in `resource_defaults.tags` and inherited by every managed resource. Providers apply them as AWS tags only to resource types that support tagging. The effective tags are automatically copied into resource dimensions, including for resources such as DNS record sets that cannot hold AWS tags. Query by tag names, for example `dimensions[orgId]` and `dimensions[endpointType]`. Explicit resource dimensions take precedence on a name collision. This does not automatically add tag inputs to intent dimensions. No top-level `tags` input is accepted.

The template declares `idempotency_keys: [account, endpoint_type, orgId]`. Only one live intent with this key declaration can hold a given key per intent definition, across teams and regions. Account, orgId and endpoint_type cannot change on that intent; other tag inputs remain mutable. Exact retries return the existing intent; a different request holding the same key returns `409 IDEMPOTENCY_CONFLICT`. Deleting intents retain the key until deletion completes.

The endpoint also keeps its generated `Name` tag and the provider's `trellis:node_id` ownership tag. Looked-up subnets, security groups and hosted zones are not tagged. Versions 1–3 retain their published contracts; versions 1 and 2 do not enforce the uniqueness rule. New requests default to version 4. Rebuilding with `make up-aws` applies an additive database upgrade and publishes the template without deleting existing intents.

Tag-derived resource dimensions are stored when an intent is compiled. New intents and subsequent recompiles get them; previously compiled resources are not backfilled merely by restarting the service. Tags added directly by AWS or the provider (such as `trellis:node_id`) are not included.
