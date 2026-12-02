"""Native retained-resource reads for the applied stack's explicit lookup targets."""

import json


def ecr_pages(runner, save, remaining, label, args, collection, records, *, select=None):
    """Use AWS CLI continuation tokens and preserve complete in-scope records."""
    seen, token = set(), None
    for page in range(10000):
        request = ["ecr", *args, "--max-items", "100"]
        if token:
            request += ["--starting-token", token]
        data = json.loads(runner.aws(*request, timeout=remaining()))
        rows = data.get(collection)
        if not isinstance(rows, list):
            raise ValueError("ECR omitted its result collection")
        if select is not None:
            rows = [row for row in rows if select(row)]
            data[collection] = rows
        save(f"{label}-{page}", data)
        records.extend(rows)
        token = data.get("NextToken")
        if data.get("nextToken"):
            raise ValueError("ECR returned a native token without a CLI continuation")
        if token is None:
            return
        if not isinstance(token, str) or not token or token in seen:
            raise ValueError("ECR pagination repeated or malformed")
        seen.add(token)
    raise ValueError("ECR inventory exceeded the page bound")


def collect_registry(runner, scope, categories, errors, save, remaining):
    """Discover repos in the applied run namespace and retrieve all their image metadata."""
    prefix = scope.get("app_registry_prefix")
    targets = [("declared_fixture_images", scope["fixture_repository"])]
    registry_args = []
    if prefix is not None:
        label = "declared_app_repositories"
        repositories = categories[label] = {"pages_complete": False, "records": []}
        try:
            if prefix != f"{runner.run_id}-sema":
                raise ValueError("Applied ECR prefix differs from the kept run")
            account = runner.inputs["account_id"]
            registry_args = ["--registry-id", account]
            ecr_pages(
                runner,
                save,
                remaining,
                label,
                ["describe-repositories", *registry_args],
                "repositories",
                repositories["records"],
                select=lambda row: row["repositoryName"].startswith(prefix + "/"),
            )
            names = set()
            arn_prefix = f"arn:aws:ecr:{runner.region}:{account}:repository/"
            for row in repositories["records"]:
                name = row["repositoryName"]
                if (
                    name in names
                    or row.get("registryId") != account
                    or row.get("repositoryArn") != arn_prefix + name
                ):
                    raise ValueError("Run-scoped ECR repository identity is ambiguous")
                names.add(name)
            repositories["pages_complete"] = True
            targets.extend(
                (f"declared_app_images-{i}", name) for i, name in enumerate(sorted(names))
            )
        except Exception as error:
            errors.append({"category": label, "error": str(error)})

    for label, name in targets:
        result = categories[label] = {"pages_complete": False, "repository": name, "records": []}
        try:
            ecr_pages(
                runner,
                save,
                remaining,
                label,
                [
                    "describe-images",
                    "--repository-name",
                    name,
                    "--filter",
                    "tagStatus=ANY,imageStatus=ANY",
                    *registry_args,
                ],
                "imageDetails",
                result["records"],
            )
            if registry_args and any(
                row.get("repositoryName") != name or row.get("registryId") != account
                for row in result["records"]
            ):
                raise ValueError("ECR image records differ from the requested repository")
            result["pages_complete"] = True
        except Exception as error:
            errors.append({"category": label, "error": str(error)})


def collect_declared_aws(runner, save, remaining):
    """Preserve complete pages; never infer absent resources from tag discovery.

    Only the applied stack's declared resources and registry namespace are covered.
    """
    scope = getattr(runner, "outputs", {}).get("retained_inventory_scope")
    if not scope:
        return {}, [], ["Applied stack lacks explicit native retained-resource lookup targets"]
    required = {
        "database_identifier",
        "artifact_bucket",
        "fixture_repository",
        "load_balancer_arns",
    }
    if not required <= scope.keys() <= required | {"app_registry_prefix"} or any(
        not scope[k] for k in required
    ):
        return (
            {},
            [{"category": "declared_scope", "error": "Incomplete applied inventory scope"}],
            [],
        )
    if any(not isinstance(scope[k], str) for k in required - {"load_balancer_arns"}) or (
        not isinstance(scope["load_balancer_arns"], list)
        or any(not isinstance(arn, str) or not arn for arn in scope["load_balancer_arns"])
        or len(scope["load_balancer_arns"]) != len(set(scope["load_balancer_arns"]))
    ):
        return {}, [{"category": "declared_scope", "error": "Malformed applied lookup targets"}], []
    categories, errors = {}, []

    def pages(label, args, key, response_token, request_token):
        records, seen, token = [], set(), ""
        categories[label] = {"pages_complete": False, "records": records}
        for page in range(10000):
            request = [*args, "--no-paginate"]
            if token:
                request += [request_token, token]
            data = json.loads(runner.aws(*request, timeout=remaining()))
            save(label + "-" + str(page), data)
            if not isinstance(data.get(key), list):
                raise ValueError("Native inventory omitted its result collection")
            records.extend(data[key])
            token = data.get(response_token)
            if token is None or token == "":
                categories[label]["pages_complete"] = True
                return records
            if not isinstance(token, str) or token in seen:
                raise ValueError("Native inventory pagination repeated or malformed")
            seen.add(token)
        raise ValueError("Native inventory exceeded page bound")

    operations = [
        (
            "declared_database",
            [
                "rds",
                "describe-db-instances",
                "--db-instance-identifier",
                scope["database_identifier"],
            ],
            "DBInstances",
            "Marker",
            "--marker",
        ),
        (
            "declared_database_snapshots",
            [
                "rds",
                "describe-db-snapshots",
                "--db-instance-identifier",
                scope["database_identifier"],
            ],
            "DBSnapshots",
            "Marker",
            "--marker",
        ),
        (
            "declared_load_balancers",
            [
                "elbv2",
                "describe-load-balancers",
                "--load-balancer-arns",
                *scope["load_balancer_arns"],
            ],
            "LoadBalancers",
            "NextMarker",
            "--marker",
        ),
    ]
    for label, *args in operations:
        try:
            records = pages(label, *args)
            if label == "declared_database" and (
                len(records) != 1
                or records[0].get("DBInstanceIdentifier") != scope["database_identifier"]
            ):
                raise ValueError("Declared database is absent or ambiguous in the native response")
            if label == "declared_load_balancers" and (
                len(records) != len(scope["load_balancer_arns"])
                or {r.get("LoadBalancerArn") for r in records} != set(scope["load_balancer_arns"])
            ):
                raise ValueError("Declared load balancers differ from the native response")
        except Exception as error:
            categories[label]["pages_complete"] = False
            errors.append({"category": label, "error": str(error)})

    collect_registry(runner, scope, categories, errors, save, remaining)

    label = "declared_artifact_versions"
    categories[label] = {"pages_complete": False, "versions": [], "delete_markers": []}
    key_marker = version_marker = ""
    seen = set()
    try:
        for page in range(10000):
            args = [
                "s3api",
                "list-object-versions",
                "--bucket",
                scope["artifact_bucket"],
                "--no-paginate",
            ]
            if key_marker:
                args += ["--key-marker", key_marker]
            if version_marker:
                args += ["--version-id-marker", version_marker]
            data = json.loads(runner.aws(*args, timeout=remaining()))
            save(label + "-" + str(page), data)
            for source, target in (("Versions", "versions"), ("DeleteMarkers", "delete_markers")):
                rows = data.get(source, [])
                if not isinstance(rows, list):
                    raise ValueError("Malformed S3 version collection")
                categories[label][target].extend(rows)
            if data.get("IsTruncated") is False:
                categories[label]["pages_complete"] = True
                break
            if data.get("IsTruncated") is not True:
                raise ValueError("S3 omitted explicit truncation state")
            pair = (data.get("NextKeyMarker"), data.get("NextVersionIdMarker", ""))
            if not pair[0] or not all(isinstance(v, str) for v in pair) or pair in seen:
                raise ValueError("S3 version pagination repeated or malformed")
            seen.add(pair)
            key_marker, version_marker = pair
        else:
            raise ValueError("S3 version inventory exceeded page bound")
    except Exception as error:
        errors.append({"category": label, "error": str(error)})
    gaps = ["Native declared scope excludes IAM and other buckets"]
    if scope.get("app_registry_prefix") is None:
        gaps.append("Applied stack lacks an explicit dynamic app repository namespace")
    return categories, errors, gaps
