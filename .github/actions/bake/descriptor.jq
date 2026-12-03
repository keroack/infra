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
if type == "object" and only(["schema", "bake_file", "checks"]) and
  .schema == 1 and (.bake_file | safe_path) and
  (.checks | type == "object" and length > 0 and
    all(to_entries[];
      (.key | target_name) and
      (.value | type == "object" and only(["paths", "cache_source"]) and
        (.paths | type == "array" and length > 0 and all(.[]; check_path)) and
        (if has("cache_source") then (.cache_source | target_name) else true end))))
then .
else error("Invalid CI descriptor schema or unsupported field")
end
