#!/usr/bin/env bash
# Prove nothing is still billing.
#
# `terraform destroy` reporting success is not the same as nothing running. State
# can drift, a resource can be created outside Terraform, and a failed destroy can
# leave a subset behind. The failure mode that actually costs money is a forgotten
# instance, so the teardown is verified against the API rather than against state.
#
# Exits non-zero if anything db-lt-shaped still exists.
set -euo pipefail

PROFILE="${AWS_PROFILE:-personal}"
REGION="${AWS_REGION:-us-east-1}"
export AWS_PROFILE="$PROFILE"

fail=0
check() {
	label="$1"; count="$2"
	printf '  %-34s %s\n' "$label" "$count"
	if [ "$count" != "0" ] && [ "$count" != "None" ]; then fail=1; fi
}

echo "teardown check — profile=$PROFILE region=$REGION"

check "EC2 instances (non-terminated)" \
	"$(aws ec2 describe-instances --region "$REGION" \
		--filters "Name=instance-state-name,Values=pending,running,stopping,stopped" \
		          "Name=tag:Project,Values=db-lt" \
		--query 'length(Reservations[].Instances[])' --output text)"

check "RDS instances" \
	"$(aws rds describe-db-instances --region "$REGION" \
		--query "length(DBInstances[?starts_with(DBInstanceIdentifier,'db-lt')])" --output text)"

check "VPCs" \
	"$(aws ec2 describe-vpcs --region "$REGION" \
		--filters "Name=tag:Project,Values=db-lt" --query 'length(Vpcs)' --output text)"

check "EBS volumes" \
	"$(aws ec2 describe-volumes --region "$REGION" \
		--filters "Name=tag:Project,Values=db-lt" --query 'length(Volumes)' --output text)"

# Snapshots are the classic survivor: skip_final_snapshot is set, but a manual one
# taken during a debugging session outlives every destroy and bills quietly.
check "RDS snapshots" \
	"$(aws rds describe-db-snapshots --region "$REGION" --snapshot-type manual \
		--query "length(DBSnapshots[?starts_with(DBInstanceIdentifier,'db-lt')])" --output text)"

check "S3 buckets" \
	"$(aws s3api list-buckets --query "length(Buckets[?starts_with(Name,'db-lt')])" --output text)"

check "Secrets" \
	"$(aws secretsmanager list-secrets --region "$REGION" \
		--query "length(SecretList[?starts_with(Name,'db-lt')])" --output text)"

if [ "$fail" -ne 0 ]; then
	echo "STILL BILLING — resources above are not zero" >&2
	exit 1
fi
echo "clean: nothing db-lt-shaped is running in $REGION"
