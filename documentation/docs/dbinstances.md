---
icon: lucide/server
---

# Database Instances

DbInstance is a resource that connects the operator to a Database server and defines some rules for Database/DbUser management.

## How to configure a DbInstance

You need to have a **PostgreSQL**, a **MySQL** or a **ClickHouse** server running, and it has to be accessible by the operator. You also need a user with sufficient permissions, if it's fine in your environment, I would suggest to use an admin user.

A lot of DbInstance values are using the internal `ValueSource` type, so once you know how to use it, you can configure a DbInstance resource.

### ValueSource

Value source allows users to either set a value directly or read a value from any ConfigMap or Secret in the cluster.

For example, this reads a key "user" from a secret named "my-secret" from the "my-namespace" namespace:

```yaml
username:
  valueFrom:
    secret:
      key: user
      name: my-secret
      namespace: my-namespace
```

This does the same, but with a configmap instead of a secret:

```yaml
username:
  valueFrom:
    configMap:
      key: user
      name: my-secret
      namespace: my-namespace
```

And this one sets a value directly from the DbInstance manifest:

```yaml
username:
  value: my-username
```

Value can only be a string, so if you define a port as a value, you should use quotation marks: `"5432"`

If you have a db-operator webhook enabled, it will only allow reading password from a secret.

### Creating a DbInstance

```yaml
apiVersion: kinda.rocks/v1
kind: DbInstance
metadata:
  name: cloudnative-pg
spec:
  auth:
    username:
      value: admin
    password:
      valueFrom:
        secret:
          namespace: databases
          name: cloudnative-admin-creds
          key: password
  endpoint:
    host:
      value: cloudnative-pg.databases.svc.cluster.local
    port:
      value: "5432"
  engine: postgres
```

### ClickHouse

Set `engine` to `clickhouse` and point the endpoint to the native protocol port (9000 by default).
The admin user needs `access_management` and the rights it grants to others, for example `GRANT ALL ON *.* WITH GRANT OPTION`.

ClickHouse clusters are an experimental feature, so the cluster name is set with the `kinda.rocks/clickhouse-cluster` annotation for now. When it is set, databases are created with the `Replicated` engine and `ON CLUSTER`, and users and grants are created with `ON CLUSTER` too.
The cluster has to be defined in `remote_servers`, ClickHouse Keeper (or ZooKeeper) has to be configured, and every node needs the `{shard}` and `{replica}` macros.
Without the annotation, databases and users are created on the node the operator is connected to.

```yaml
apiVersion: kinda.rocks/v1
kind: DbInstance
metadata:
  name: clickhouse
  annotations:
    kinda.rocks/clickhouse-cluster: default
spec:
  auth:
    username:
      value: admin
    password:
      valueFrom:
        secret:
          namespace: databases
          name: clickhouse-admin-creds
          key: password
  endpoint:
    host:
      value: clickhouse.databases.svc.cluster.local
    port:
      value: "9000"
  engine: clickhouse
  instanceVars:
    HTTP_PORT: "8123"
```

The operator only uses the native port. If applications need the HTTP port, it can be passed through `instanceVars` and used in credentials templates as `{{ .InstanceVar "HTTP_PORT" }}`.

## Automatic Reconciliation on Resource Changes

The `DbInstance` controller automatically reconciles when referenced `Secrets` or `ConfigMaps` change. The controller adds the label `kinda.rocks/dbinstance-name: <dbinstance-name>` to all Secrets or ConfigMaps that are referenced by a particular `DbInstance`.

**Note:** Since the operator uses a label to track the relationship, there is a **one-to-one relationship** between the `DbInstance` and its referenced resources. Sharing a Secret or ConfigMap between multiple `DbInstance` objects is discouraged, as the labeling won't be consistent.

## Additional configurations

### NamespaceFilters

By default the operator is allowed to create Databases in all namespaces. You can specify allowed namespaces per instance using `.namespaceFilters`

```yaml
kind: DbInstance
spec:
  namespaceFilters:
    - test-*
```

Would only allow Databases in namespaces that match the `test-*` regex

### GrantRules

It's possible to set rules to automatically add extra grants to Databases. It can be used, if for example developers connect to a database server with a "developer" role, and you would like all Databases deployed to the `dev-*` namespaces to be available for them:

```yaml
kind: DbInstance
spec:
  grantRules:
    - namespace: dev-*
      role: developer
      accessLevel: readWrite
```

Currently grants are automatically created, but automatically removing them is not yet supported.

### Allowed Privileges

To use the `.extraPrivileges` feature of `DbUsers`, you also need to enable the privileges on the instance level. Extra privileges is a list of roles that can be granted to `DbUsers`. For example:

```yaml
spec:
  generic:
    allowedPrivileges:
      - namespace: dev-*
        role: readOnlyAdmin
      - namespace: "*"
        role: rds-iam
```

Then you will be able to assign these roles to DbUsers. The roles are not managed by the operator, they must be already present on a server when a user is created.

### Instance Vars

It may happen that you need to share the same variable in the Database/DbUser [templates](templates.md). Let's say you have a **RW** and **RO** urls, and your application need two env variables to connect: one - for actively writing, and another - only for reading.

The **RW** URL will be available anyway, but how to set a **RO** one.

Without the instance vars you could just create a template with a hardcoded string in it:

```yaml
templates:
  - name: PG_READONLYHOST
    secret: false
    template: "my-read-only-postgres-url.test"
```

Or you can use the instance variables.

```yaml
kind: DbInstance
spec:
  instanceVars:
    PG_READONLYHOST: my-read-only-postgres-url.test
```

And then later use it in a template like that:

```yaml
templates:
  - name: PG_READONLYHOST
    secret: false
    template: '{{ .instanceVar "PG_READONLYHOST" }}'
```

If a value of a variable is changed on the instance, it will be also synced for each Database and User.

### Using SSL connection

By default, db-operator uses a non-SSL connection to database instances.
In case you are using a public connection, you can enable the SSL connection.
To use ssl connection, set `sslConnection.enabled` to `true` in `DbInstance` spec.

#### No SSL

- postgres: disable
- mysql: disabled
- clickhouse: false

```YAML
apiVersion: kinda.rocks/v1beta1
kind: DbInstance
metadata:
  name: example-generic
spec:
  endpoint:
    host: {}
    port: {}
    sslConnection:
      enabled: false
      skip-verify: false
```

#### Always SSL (skip verification)

- postgres: require
- mysql: required
- clickhouse: true

```YAML
apiVersion: kinda.rocks/v1beta1
kind: DbInstance
metadata:
  name: example-generic
spec:
  endpoint:
    host: {}
    port: {}
    sslConnection:
      enabled: true
      skip-verify: true
```

#### Always SSL (verify that the certificate presented by the server was signed by a trusted CA)

- postgres: verify-ca
- mysql: verify_ca
- clickhouse: true

```YAML
apiVersion: kinda.rocks/v1beta1
kind: DbInstance
metadata:
  name: example-generic
spec:
  endpoint:
    host: {}
    port: {}
    sslConnection:
      enabled: true
      skip-verify: false
```

### Admin password rotation

With `auth.rotation.enabled`, the configured username and password are used only once, to create a secret that the operator owns. From then on the operator logs in with that secret and changes the admin password every `interval` (default `720h`).

```yaml
spec:
  auth:
    username:
      value: postgres
    password:
      valueFrom:
        secretKeyRef:
          name: initial-admin
          namespace: db-operator
          key: password
    rotation:
      enabled: true
      interval: 168h
      # optional, defaults to <dbinstance name>-admin in the operator namespace
      secret:
        name: main-admin
        namespace: db-operator
```

The new password is stored in the `pending-password` key before it is applied, so an interrupted rotation is finished on the next reconcile. The initial secret is not updated, so it stops working after the first rotation.

### DbInstance Status

DbInstance status contains some information about Database server:

- Database version: For example: 17.6 (Debian 17.6-2.pgdg11+1)
- serverStatus.Databases: It's a list of all databases found on a server
- serverStatus.Users: It's a list of all users found on a server
- serverStatus.DatabaseCount: An amount of all databases on a server
- serverStatus.ManagedDatabaseCount: An amount of all databases on a server that are managed by the operator

Lists of users and databases can be disabled by setting the `databaseAwareness` to `false` in the operator config.

Database version is not checked on each reconciliation, but only once the TTL has expired. TTL can be set in the config as `serverVersionTTL`, default value is 1 hour.
