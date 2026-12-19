# provider/fake

**A pretend cloud, for development and tests.** It keeps the same [contract](../README.md) as a real provider, but its "resources" are rows in Postgres, so they survive a restart.

It owns its tables (`schema.sql`, in the schema `fake_cloud`) and makes them when it starts. Trellis's own schema knows nothing about them.

| Call | What it does |
|---|---|
| `Apply` | Finds the resource with this node id and updates it, or makes one |
| `Read` | Returns the resource, or `ErrNotFound` |
| `Delete` | Removes the row |
| `Lookup` | Pretends that whatever is asked for exists |

Every resource reports `Arn` (`arn:fake:<type>:<id>`), `Id` and its own properties.

## Make it misbehave

**Fail:** add a fault, and matching calls fail before anything is changed.

```sql
INSERT INTO fake_cloud.faults (type, operation, class, code, message, remaining)
VALUES ('AWS::S3::Bucket', 'apply', 'transient', 'THROTTLED', 'slow down', 2);
```

| Column | Meaning |
|---|---|
| `type` or `node_id` | Which calls it hits. One of them is required. |
| `operation` | `apply`, `delete`, `read` or `lookup`. Empty means all but read. |
| `class`, `code`, `message` | The error |
| `remaining` | How many calls it fails. Empty means every call. |

**Change something outside Trellis:** update or delete a row in `fake_cloud.resources`.

| Setting | Effect |
|---|---|
| `TRELLIS_FAKE_CREATE_TAKES=30s` | A new resource stays in progress for 30 seconds, like a database would |
| `TRELLIS_FAKE_STALL_AFTER_CREATE=30s` | Sleeps after making the resource and before answering. Stop the program then to imitate a crash. |
