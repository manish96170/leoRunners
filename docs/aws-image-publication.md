# Image Publication Contract

The Fargate service runs one container image, referenced by an **immutable
digest**. The module refuses mutable tags: `image_digest` must match
`sha256:<64 lowercase hex>`, and the ECR repository it creates has immutable
tags, scan on push, and a lifecycle policy.

There is currently no official public LeoRunners image. Each deployment
builds from a reviewed revision and publishes to a registry it controls.

## Contract

- Build from the repository root with the checked-in `Dockerfile` at an exact commit (or release tag). Record the commit.
- Build for the architecture the task runs: `X86_64` (default) maps to `linux/amd64`, `ARM64` to `linux/arm64`. Set `cpu_architecture` to match.
- The image runs as UID/GID `65532`, listens on `LISTEN_ADDR` (default `:8080`), serves `GET /healthz`, and ships no credentials. Configuration comes from environment variables and Secrets Manager references at runtime.
- Tag with a version label for humans (tags are immutable in the created repository) and deploy by digest. Never deploy `latest`.
- Review the ECR scan findings before the digest is approved.
- Record, with the change request: source commit, build date, builder, digest, and scan result.

## One commit for the image and the modules

The controller image and the Terraform modules that deploy it must always come
from the same commit. Modules are pinned by commit SHA in the deployment; build
the image from that exact commit, and when the pin moves, rebuild the image and
move the digest with it. Never combine an image from one commit with modules
from another: the controller and the environment it is given (variables, IAM,
timeouts) change together.

`tools/image-publication/record.sh` makes this checkable:

- `create` writes a small JSON record binding the image digest to the commit,
  with the platform and a UTC time. It names no registry, holds no credentials
  and refuses to overwrite a record. Without `--commit` it uses `HEAD` and
  requires a clean working tree.
- `check` fails unless the record's commit equals the commit the modules are
  pinned to (both full 40-character SHAs) and the record is well formed.

Keep the record with the change request, not in this repository. Run `check`
before every plan or apply that changes either side.

## Build and publish

Build from a clean checkout of the exact commit. The build also stamps the
commit into the image as the standard OCI revision label, and writes a metadata
file from which the digest is read (more reliable than asking the registry
afterwards):

```sh
COMMIT=$(git rev-parse HEAD)   # must equal the commit the modules are pinned to
test -z "$(git status --porcelain)"

docker buildx build \
  --platform linux/amd64 \
  --label "org.opencontainers.image.revision=$COMMIT" \
  --provenance=false --sbom=false \
  --metadata-file build-metadata.json \
  --tag "$REPO_URL:$TAG" --push .

tools/image-publication/record.sh create \
  --metadata build-metadata.json --platform linux/amd64 \
  --commit "$COMMIT" --out "image-record-$COMMIT.json"

tools/image-publication/record.sh check \
  --record "image-record-$COMMIT.json" --modules-commit "$COMMIT"
```

`REPO_URL` and `TAG` are your registry repository and a human-readable version
label; nothing here assumes a registry. `--provenance=false --sbom=false` keeps
the pushed object a single image manifest, so the digest in the record is the
digest of exactly one image (attestation manifests would turn it into an index).
Add signing or attestation in your own registry or admission process.

## Publish to the created repository

```sh
# Outputs from phase 1
REPO_URL=$(terraform output -raw ecr_repository_url)
REGION=us-east-1
TAG=v0.1.0

aws ecr get-login-password --region "$REGION" \
  | docker login --username AWS --password-stdin "${REPO_URL%%/*}"

# build and push as in "Build and publish" above, with --tag "$REPO_URL:$TAG"

aws ecr describe-images --region "$REGION" \
  --repository-name "${REPO_URL#*/}" --image-ids imageTag="$TAG" \
  --query 'imageDetails[0].imageDigest' --output text
```

The printed digest must equal the one in the record. Pass it as `image_digest`. The service uses
`<repository_url>@<digest>`; the tag is not part of the reference.

## Using an existing registry

Set `create_ecr_repository = false` and `image_repository` to the repository
URI (without tag or digest). Grant the ECS execution role pull access through
that registry's own policy.

## Rollback

Point `image_digest` at a previously approved digest. The lifecycle policy
keeps the most recent `ecr_max_image_count` images (default 50), so keep that
above the number of digests you may roll back to.

## Notes

- The `STATE_PATH` default baked into the image is ignored when `DYNAMODB_TABLE_NAME` is set, which the module always does. The container runs with a read-only root filesystem and all Linux capabilities dropped.
- A signed or attested image is better than an unsigned one. The module does not enforce signing; add it in your registry or admission process.
