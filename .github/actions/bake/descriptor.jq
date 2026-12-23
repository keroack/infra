# Native gap: Docker Bake and jq schemas do not enforce Infra's CI check descriptor contract.
def only($keys): (keys_unsorted - $keys | length) == 0;
def safe_path:
  type == "string" and length > 0 and
  (test("[\\x00-\\x1f\\x7f\\\\]") | not) and
  (test("^(/|[A-Za-z]:)|(^|/)\\.\\.?(/|$)|//|/$|(^|/)\\.git(/|$)") | not);
def check_path:
  type == "string" and length > 0 and
  (test("[\\x00-\\x1f\\x7f\\\\]") | not) and
  (if . == "." then true
   else (test("^(/|[A-Za-z]:)|(^|/)\\.\\.?(/|$)|//|/$|(^|/)\\.git(/|$)") | not)
   end);
def target_name:
  type == "string" and test("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,47}$");
def arc_runner:
  type == "string" and test("\\Aubuntu-24\\.04-[1-9][0-9]*c-[1-9][0-9]*g\\z");
if type == "object" and only(["schema", "bake_file", "runner", "checks", "infra_checkout"]) and
  .schema == 1 and (.bake_file | safe_path) and
  (if has("infra_checkout") then (.infra_checkout | type == "boolean") else true end) and
  (if has("runner") then (.runner | arc_runner) else true end) and
  (.checks | type == "object" and length > 0 and
    all(to_entries[];
      (.key | target_name) and
      (.value | type == "object" and only(["paths", "cache_source", "compiled"]) and
        (.paths | type == "array" and length > 0 and all(.[]; check_path)) and
        (if has("cache_source") then (.cache_source | target_name) else true end) and
        (if has("compiled") then (.compiled | type == "boolean") else true end))))
then .
else error("Invalid CI descriptor schema or unsupported field")
end
