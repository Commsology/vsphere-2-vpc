# Remove v2vd and its control VSI with Terraform

Keep what you need from the control VSI, remove the rule you added on the VBR server, and destroy the install with `terraform destroy`.

![Destroy removes the control server and what Terraform created. Finish or cancel every move and keep the records you need. Remove your rules from other security groups, then run terraform destroy. List resources by prefix and confirm none is left.](images/remove-with-terraform.drawio.svg)

[Download the editable diagram](images/remove-with-terraform.drawio.svg). Bold labels show what this page covers and grey labels show the context. Each number on an arrow matches a line of the key.

Key to the diagram:

1. Finish or cancel every move and keep the records you need
2. Remove your rules from other security groups, then run terraform destroy
3. List resources by prefix and confirm none is left

`terraform destroy` removes everything the module made: the control VSI, its data volume, the security group, the reserved address, the worker image and the build VSI, the install bucket and its objects, the trusted profile and the Transit Gateway connection. It does not remove the move records you still want, the servers that moves created, your API key, the Object Storage instance or the subnets.

## Terms used in this page

- **Control VSI:** the virtual server that runs `v2vd`.
- **Data volume:** the volume that holds the move records and logs. Destroy deletes it.
- **Name prefix:** the start of the name of everything the module made. It is `name_prefix`, default `v2v`.

## Step 1: Finish or cancel every move

A move that is still running when the control VSI goes cannot be finished or tidied. List the moves and wait for them, or cancel them, before you destroy.

```text
v2v move list
```

## Step 2: Keep the records you need

The records are on the data volume, which destroy deletes. Copy them first. The archive holds the logs of every move, and the certificate of `v2vd`, so keep it private. The command leaves out the file that holds the logins.

```text
ssh ubuntu@<control_vsi_ip> sudo tar -C /var/lib/v2vd --exclude=v2vd.env -czf - . > v2vd-records.tar.gz
```

## Step 3: Remove your rules from other security groups

Terraform cannot delete the module's security group while a rule on another group names it. If you added a rule for `security_group_id` on the VBR server's security group (port 9419), or on a worker's group (port 22), delete it.

```text
ibmcloud is security-group-rules <vbr security group> --output json
ibmcloud is security-group-rule-delete <vbr security group> <rule id> --force
```


## Step 4: Destroy the install

```text
cd deploy/terraform && terraform destroy
```

Check the plan lists only resources with your name prefix.

## Step 5: Check that nothing with the prefix is left

Set `PREFIX` to your `name_prefix`. The first loop covers what carries a name and tags. The second covers what cannot carry a tag, which the `untagged_resources` output listed at install: compare each against that list.

```text
PREFIX=v2v
for t in instances volumes images security-groups endpoint-gateways; do printf '%s: ' $t; ibmcloud is $t --output json | python3 -c 'import json,sys;n=[x["name"] for x in json.load(sys.stdin) if x["name"].startswith("'$PREFIX'-")];print(n or "none")'; done
for s in $(ibmcloud is subnets --output json | python3 -c 'import json,sys;print(*[x["name"] for x in json.load(sys.stdin)])'); do ibmcloud is subnet-reserved-ips "$s" --output json | python3 -c 'import json,sys;[print(sys.argv[1], x["name"]) for x in json.load(sys.stdin) if x["name"].startswith(sys.argv[2]+"-")]' "$s" "$PREFIX"; done | grep . || echo "reserved addresses: none"
ibmcloud iam trusted-profiles | grep "$PREFIX-" || echo "trusted profiles: none"
ibmcloud cos buckets --ibm-service-instance-id <COS instance CRN or GUID> | grep "$PREFIX-install" || echo "buckets: none"
ibmcloud tg connections <transit gateway> | grep "$PREFIX-vpc" || echo "connections: none"
```

The reserved-address loop lists each subnet's addresses whose name starts with the prefix. Every check says `none`, unless moves you kept still hold servers or volumes with that prefix. Security group rules go with their groups. Other runs in a shared account may use the same prefix, so match each name against the ledger before you delete anything.

## Next steps

- [Install v2vd with Terraform](install-with-terraform.md) again, if you need a new control VSI. The data volume is deleted, so a new install starts with no records.
