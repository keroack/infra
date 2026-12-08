# Native gap: Docker Bake and jq schemas do not enforce Infra's image descriptor and scoped gitlink contract.
def only($keys): (keys_unsorted - $keys | length) == 0;
def path:
  type == "string" and length > 0 and
  (test("[\\x00-\\x1f\\x7f\\\\]") | not) and
  (test("^(/|[A-Za-z]:)|(^|/)\\.\\.?(/|$)|//|/$|(^|/)\\.git(/|$)") | not);
def scoped_path:
  path and (test("[:*?\\[]|(^|/)\\.git(/|$)"; "i") | not);
def scoped:
  type == "object" and only(["gitlink", "directories"]) and
  (.gitlink | scoped_path) and
  (.directories | type == "array" and length > 0 and
    all(.[]; type == "object" and only(["path", "tree"]) and
      (.path | scoped_path) and (.tree | type == "string" and test("\\A[0-9a-f]{40}\\z"))));
def repository:
  type == "string" and test("^[a-z0-9][a-z0-9._:/-]*$") and
  (test("://|//|\\.\\.|/$|:([^/]+)$") | not);
def arc_runner:
  type == "string" and test("\\Aubuntu-24\\.04-[1-9][0-9]*c-[1-9][0-9]*g\\z");
if type == "object" and only(["schema", "bake_file", "runner", "images"]) and
  .schema == 1 and (.bake_file | path) and
  (if has("runner") then (.runner | arc_runner) else true end) and
  (.images | type == "object" and length > 0 and
    all(to_entries[];
      (.key | test("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,47}$")) and
      (.value | type == "object" and only(["repository", "build_paths", "platforms", "version"]) and
        (.repository | repository) and
        (if has("platforms") then (.platforms | type == "array" and
          sort == ["linux/amd64", "linux/arm64"]) else true end) and
        (if has("version") then (.version as $version | ($version | path) and
          any(.build_paths[] | strings; . as $path | $version == $path or ($version | startswith($path + "/")))) else true end) and
        (.build_paths | type == "array" and length > 0 and any(.[]; path) and all(.[]; path or scoped)))))
then .
else error("Invalid image descriptor schema or unsupported field")
end
