def digest: type == "string" and test("\\Asha256:[0-9a-f]{64}\\z");
.schema == 1 and .source_commit == $commit and .git_ref == $ref and
  (.images[$target] | .repository == $repository and .container_client == "remote" and
    .source == "built" and .published == false and has("digest") and .digest == null and
    has("reference") and .reference == null and (has("platform") | not) and
    .platforms == ["linux/amd64", "linux/arm64"]) and
  ($root | digest) and
  ($children | type == "object" and keys == ["linux/amd64", "linux/arm64"] and
    all(.[]; digest) and ([.[]] | unique | length) == 2) and
  (.export.buildkit | type == "string" and test("^v[0-9]+[.][0-9]+[.][0-9]+")) and
  .export.archives[$target] == {digest: $root, sha256: $archive_sha, children: $children}
