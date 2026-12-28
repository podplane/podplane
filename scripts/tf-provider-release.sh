#!/usr/bin/env bash
# Podplane <https://podplane.dev>
# Copyright The Podplane Authors
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

# Run from the source repository. Only "publish" writes to Git or GitHub.
action=${1:?usage: tf-provider-release.sh metadata|check|publish SOURCE_TAG [PUBLICATION_CHECKOUT]}
tag=${2:?source tag required}
repo=podplane/terraform-provider-podplane

fail() {
  echo "$*" >&2
  exit 1
}

case $action in
  metadata|check|publish) ;;
  *) fail "Unknown action: $action (expected metadata, check, or publish)" ;;
esac

# Require a clean source checkout at the requested release tag.
version=$(go run ./scripts/tf-provider-version "$tag")
commit=$(git rev-parse HEAD)
[[ $tag == v* && $version != 0.0.0-dev ]] || fail "Expected a release tag prefixed with v: $tag"
[[ $(git rev-parse "refs/tags/$tag^{commit}") == "$commit" ]] || fail "Source HEAD does not match $tag"
status=$(git status --porcelain --untracked-files=all)
[[ -z $status ]] || fail 'Source checkout has uncommitted changes'

metadata=$(jq -n --arg tag "$tag" --arg commit "$commit" --arg version "$version" '{
  source_repository: "podplane/podplane",
  source_tag: $tag,
  source_commit: $commit,
  provider_version: $version
}')

if [[ $action == metadata ]]; then
  printf '%s\n' "$metadata"
  exit
fi

checkout=${3:?publication checkout required}
provider_tag=v$version
prefix=terraform-provider-podplane_$version
status=$(git -C "$checkout" status --porcelain --untracked-files=all)
[[ -z $status ]] || fail 'Publication checkout has uncommitted changes'
case $(git -C "$checkout" remote get-url origin) in
  "https://github.com/$repo"|"https://github.com/$repo.git"|"git@github.com:$repo.git") ;;
  *) fail "Publication origin must be $repo" ;;
esac
branch=$(git -C "$checkout" symbolic-ref --short HEAD)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Prepare exactly the files managed in the publication repository.
publication="$tmp/publication"
mkdir -p "$publication/docs"
printf '%s\n' "$metadata" > "$publication/release-metadata.json"
cp cmd/terraform-provider-podplane/docs.md "$publication/docs/index.md"
cp cmd/terraform-provider-podplane/terraform-registry-manifest.json "$publication/"

# Compare the managed publication files, not the current publication branch:
# it may already contain a newer release when an older workflow is retried.
has_tag=$(git -C "$checkout" tag --list "$provider_tag")
if [[ -n $has_tag ]]; then
  mkdir "$tmp/tag"
  git -C "$checkout" archive "$provider_tag" docs terraform-registry-manifest.json release-metadata.json | tar -x -C "$tmp/tag"
  diff -r "$publication" "$tmp/tag"
fi

# Listing distinguishes a missing release from authentication/network failures.
gh api --paginate --slurp "repos/$repo/releases" > "$tmp/releases.json"
state=$(jq -r --arg tag "$provider_tag" '
  [.[][] | select(.tag_name == $tag)] |
  if length == 0 then "new"
  elif .[0].draft then "draft"
  else "published"
  end
' "$tmp/releases.json")
if [[ $state == draft ]]; then
  fail 'Provider draft exists; inspect and recover it manually. No assets will be replaced.'
fi

# Both reused and newly prepared releases must contain this exact asset set.
{
  for platform in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64; do
    printf '%s\n' \
      "${prefix}_${platform}.zip" \
      "${prefix}_${platform}.zip.spdx.json" \
      "${prefix}_${platform}_binary.spdx.json"
  done
  printf '%s\n' \
    "${prefix}_manifest.json" \
    release-metadata.json \
    "${prefix}_SHA256SUMS" \
    "${prefix}_SHA256SUMS.sig" \
    "${prefix}_SHA512SUMS" \
    "${prefix}_SHA512SUMS.bundle"
} | LC_ALL=C sort > "$tmp/expected"

check_assets() {
  find "$1" -type f -exec basename {} \; | LC_ALL=C sort > "$tmp/actual"
  diff "$tmp/expected" "$tmp/actual"
}

if [[ $state == published ]]; then
  [[ -n $has_tag ]] || fail "Published release is missing local tag $provider_tag; fetch publication tags"
  mkdir "$tmp/assets"
  gh release download "$provider_tag" --repo "$repo" --dir "$tmp/assets"
  check_assets "$tmp/assets"
  cmp "$publication/release-metadata.json" "$tmp/assets/release-metadata.json"
  cmp "$publication/terraform-registry-manifest.json" "$tmp/assets/${prefix}_manifest.json"
  (
    cd "$tmp/assets"
    cosign verify-blob --bundle "${prefix}_SHA512SUMS.bundle" \
      --certificate-identity "https://github.com/podplane/podplane/.github/workflows/release.yaml@refs/tags/$tag" \
      --certificate-oidc-issuer https://token.actions.githubusercontent.com "${prefix}_SHA512SUMS"
    shasum -a 512 -c "${prefix}_SHA512SUMS"
    shasum -a 256 -c "${prefix}_SHA256SUMS"
    gpg --batch --status-fd 1 --verify "${prefix}_SHA256SUMS.sig" "${prefix}_SHA256SUMS" > "$tmp/gpg-status"
    # GPG may report the signing subkey first and its primary key last.
    awk -v key="${GPG_FINGERPRINT:?}" '
      $2 == "VALIDSIG" && ($3 == key || $NF == key) { valid = 1 }
      END { exit !valid }
    ' "$tmp/gpg-status"
  )
  echo 'Provider release verified; reusing immutable assets.' >&2
  echo 'publish=false' >> "${GITHUB_OUTPUT:?}"
  exit
fi

if [[ $action == check ]]; then
  echo 'publish=true' >> "${GITHUB_OUTPUT:?}"
  exit
fi

# GoReleaser owns archives, SBOMs and Registry checksums/signatures. Add the
# SHA-512/Cosign checksum bundle required by the project release standard.
out=${TF_PROVIDER_RELEASE_ASSETS:?TF provider asset directory required}
cp "$publication/terraform-registry-manifest.json" "$out/${prefix}_manifest.json"
cp "$publication/release-metadata.json" "$out/release-metadata.json"
(
  cd "$out"
  shasum -a 256 -c "${prefix}_SHA256SUMS"
  shasum -a 512 ./*.zip ./*.json ./*_SHA256SUMS ./*_SHA256SUMS.sig > "${prefix}_SHA512SUMS"
  cosign sign-blob --yes --bundle "${prefix}_SHA512SUMS.bundle" "${prefix}_SHA512SUMS"
)
check_assets "$out"

headline="Publish provider $version from $tag (${commit:0:8})"
bot='podplane-tf-provider-release[bot]'
if [[ -z $has_tag ]]; then
  rm -rf "$checkout/docs"
  cp -R "$publication/." "$checkout/"
  git -C "$checkout" add -- docs terraform-registry-manifest.json release-metadata.json
  parent=$(git -C "$checkout" rev-parse HEAD)
  tree=$(git -C "$checkout" write-tree)
  if [[ $tree == "$(git -C "$checkout" rev-parse 'HEAD^{tree}')" ]]; then
    # A previous attempt may have committed the files but missed the tag.
    published=$parent
  else
    previous=$(git -C "$checkout" log -1 --fixed-strings --grep="$headline" --format=%H)
    [[ -z $previous ]] || fail "Release commit $previous is missing its tag and publication files have changed; inspect before retrying"
    # Let GitHub author and sign as the installation. The bot address is
    # only for the DCO trailer, never an author or committer override.
    bot_id=$(gh api "users/$bot" --jq .id)
    git -C "$checkout" diff --cached --no-renames --diff-filter=D --name-only -z -- docs > "$tmp/deleted"
    jq -n --arg repo "$repo" --arg branch "$branch" --arg parent "$parent" \
      --arg headline "$headline" --arg trailer "Signed-off-by: $bot <$bot_id+$bot@users.noreply.github.com>" \
      --rawfile docs "$publication/docs/index.md" --rawfile metadata "$publication/release-metadata.json" \
      --rawfile manifest "$publication/terraform-registry-manifest.json" --rawfile deleted "$tmp/deleted" '{
        query: "mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input: $input) { commit { oid } } }",
        variables: {input: {
          branch: {repositoryNameWithOwner: $repo, branchName: $branch}, expectedHeadOid: $parent,
          message: {headline: $headline, body: $trailer},
          fileChanges: {
            additions: [
              {path: "docs/index.md", contents: ($docs | @base64)},
              {path: "release-metadata.json", contents: ($metadata | @base64)},
              {path: "terraform-registry-manifest.json", contents: ($manifest | @base64)}
            ],
            deletions: ($deleted | split("\u0000") | map(select(length > 0) | {path: .}))
          }
        }}
      }' > "$tmp/commit.json"
    published=$(gh api graphql --input "$tmp/commit.json" | jq -er '.data.createCommitOnBranch.commit.oid')
  fi
else
  published=$(git -C "$checkout" rev-parse "refs/tags/$provider_tag^{commit}")
  tree=$(git -C "$checkout" rev-parse "$published^{tree}")
fi
gh api "repos/$repo/commits/$published" | jq -e --arg bot "$bot" --arg tree "$tree" --arg headline "$headline" '
  .author.login == $bot and .commit.verification.verified == true and
  .commit.tree.sha == $tree and (.commit.message | split("\n")[0]) == $headline
' >/dev/null || fail 'Expected a verified provider App commit for this release'
if [[ -z $has_tag ]]; then
  gh api --silent -X POST "repos/$repo/git/refs" -f ref="refs/tags/$provider_tag" -f sha="$published"
fi
prerelease=()
if [[ $version == *-* ]]; then prerelease=(--prerelease); fi
gh release create "$provider_tag" --repo "$repo" --verify-tag --draft "${prerelease[@]}" \
  --title "Provider $version" \
  --notes "Source: https://github.com/podplane/podplane/commit/$commit ($tag). See release-metadata.json."
gh release upload "$provider_tag" "$out"/* --repo "$repo"
gh release edit "$provider_tag" --repo "$repo" --draft=false
