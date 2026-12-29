# Invoke with jq -Rrse -f to read all of stdin as one JSON document.
def valid_question:
  if type == "string" then test("[^\\s]") and (test("[\r\n\u2028\u2029]") | not)
  else false
  end;

try fromjson catch error("Open Questions input must be a JSON array.")
| if type != "array" or any(.[]; valid_question | not) then
    error("Open Questions input must be an array of nonblank, single-line strings.")
  else
    "### Open Questions\n\n" + (
      if length == 0 then "None."
      else map("- " + gsub("^\\s+|\\s+$"; "")) | join("\n")
      end
    )
  end
