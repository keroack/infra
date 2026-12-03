def only($keys): (keys_unsorted - $keys | length) == 0;
def string_map: type == "object" and all(.[]; type == "string");
def target:
  type == "object" and
  only(["context", "dockerfile", "target", "args", "labels", "contexts", "inherits"]) and
  ((.context // ".") | type == "string") and
  ((.dockerfile // "Dockerfile") | type == "string") and
  ((.target // "") | type == "string") and
  ((.args // {}) | string_map) and ((.labels // {}) | string_map) and
  ((.contexts // {}) | string_map) and
  ((.inherits // []) | type == "array" and all(.[]; type == "string"));
if type == "object" and only(["target", "group"]) and
  (.target | type == "object" and length > 0 and all(.[]; target)) and
  ((.group // {}) | type == "object" and all(.[];
    type == "object" and only(["targets"]) and
    (.targets | type == "array" and all(.[]; type == "string")))) and
  ([.. | strings] | all((contains("${") | not) and (test("[\\x00-\\x1f\\x7f]") | not)))
then .
else error("Bake must contain static local target/group settings; dynamic or policy-owned fields are unsupported")
end
