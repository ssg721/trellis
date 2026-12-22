# provider/azure

**Makes real Azure resources.** Azure has one API for every resource, [Azure Resource Manager](https://learn.microsoft.com/azure/azure-resource-manager/management/overview) (ARM). So there is one way of working for all types, and a new type needs no code here.

> **Status:** tested against a strict stand-in for ARM (`azuretest`), with storage accounts, blob containers, networks, locks and resource groups. Not yet run against a real subscription.

## Try it

It makes real resources, so use a sandbox subscription. The example, [examples/azure/storage-account.yaml](../../examples/azure/storage-account.yaml), makes a storage account with one private container, in a resource group that exists.

**With Docker,** as a service principal:

```bash
export AZURE_TENANT_ID=… AZURE_CLIENT_ID=… AZURE_CLIENT_SECRET=…
make up-azure
```

**Without Docker,** signed in with `az login`:

```bash
make build db TEMPLATES=examples/azure/storage-account.yaml
bin/trellis-provider-azure                                        # in one terminal
TRELLIS_PROVIDERS=azure=http://127.0.0.1:9100 make run            # in another
```

Then open http://localhost:8080/ and make a `storage-account`. Delete the intent when you're done: `make down` stops Trellis, but leaves what it made in Azure.

The credentials need *Contributor* on the resource group and *Reader* on the subscription. To make resource groups, they need *Contributor* on the subscription.

## Writing a template

A resource's type has its API version in it, as in Bicep. Its properties are the resource as an [ARM template](https://learn.microsoft.com/azure/templates) has it, without `type` and `apiVersion`:

```yaml
account:
  type: Microsoft.Storage/storageAccounts@2023-05-01
  properties:
    name: "${vars.account_name}"
    location: "${vars.location}"
    kind: StorageV2
    sku: { name: Standard_LRS }
    properties:
      minimumTlsVersion: TLS1_2
```

| | |
|---|---|
| **Target** | `subscription`, `resource_group` and `location`. The fragment `azure/resource-group@1` gives all three. |
| **Location** | Say it in the resource too. The target's is only where Azure keeps a subscription's deployments. |
| **A child** | Has its parents' names in its name: `network/subnet` |
| **On another resource**, such as a lock | Give that resource's id as `scope` |
| **A resource group** | `Microsoft.Resources/resourceGroups`, with the target's own name |
| **Outputs** | Everything Azure shows. What is under `properties` is at the top too: `${account.primaryEndpoints}`. |
| **Lookup** | `name`, and `resourceGroup` if it isn't the target's. Works for every type. |

## What it does

| Call | In Azure |
|---|---|
| Create, update | Starts an ARM deployment with this one resource and answers "in progress", until it has finished |
| Read | Reads the resource |
| Delete | Deletes the resource and answers "in progress", until it is gone |

**The deployment is named after Trellis's token**, `trellis-<token>`. So ARM remembers what was started: after a crash or a lost answer, the next call finds the same deployment, and never starts a second one.

**Every value is sent as a parameter**, never in the template. Text a user sends can't run as an ARM expression, and secrets don't stay in Azure's deployment history.

**An update sends the whole resource**, as ARM wants it. A setting the template doesn't mention goes back to Azure's default, or stays: that is up to the service. Tags other people added stay.

## It only touches what is its own

Every resource that can have tags gets `trellis-node-id`. (Not `trellis:node_id`, as on AWS: some Azure services refuse a colon.)

| It finds | It does |
|---|---|
| Something with the name already, without our tag | Stops: `RESOURCE_ALREADY_EXISTS`. It never takes it over. |
| Our resource, but the tag is gone | Stops: `RESOURCE_NOT_OURS`. It won't change or delete it. |
| A resource group with something in it, to delete | Waits: `AZURE_GROUP_NOT_EMPTY`. Azure would delete all of it. |
| A name or `scope` outside the target | Stops: `AZURE_OUTSIDE_TARGET` |

**Deleting a storage account deletes the data in it.** Azure doesn't stop that, as AWS does for a bucket.

## How the code is laid out

```
azure
├── azure.go       Apply, Read, Delete, Lookup
├── resource.go    one request on one resource
├── deletions.go   the deletes that are going on
├── tags.go        the tag that says a resource is ours
├── errors.go      what each ARM error means for Trellis
├── arm/           the calls to ARM; knows nothing of Trellis
└── azuretest/     the stand-in for ARM
```

## When something fails

Users see a code and a plain message, never a name or a subscription. Azure's own words are in the provider's log, next to the node's id.

## Another Azure cloud

Set both addresses. For Azure in China: `TRELLIS_AZURE_ENDPOINT=https://management.chinacloudapi.cn` and `AZURE_AUTHORITY_HOST=https://login.chinacloudapi.cn`.

## Not supported yet

- **Changing what can only be chosen at creation**, such as a name or a location: `REPLACE_NOT_SUPPORTED`.
- **Another API version for a resource that exists.** The version is part of the type, and Trellis takes another type for another resource.
- **Several tenants** with one provider. Run one for each.
- **Values Azure changes by itself** inside `properties`, such as a database's oldest restore point, look like a change by hand. The resource is then deployed again, as it was asked for.
- **A value deeper inside an output**, such as only the blob address in `primaryEndpoints`.
