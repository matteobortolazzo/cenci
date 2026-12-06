if (.enrolled | type) != "boolean" or (.session | type) != "string"
    or (.onboarding | IN("", "configured", "declined") | not) then
  error("autonomy status lacks machine-local onboarding information")
elif $all or .onboarding == "" or
    (.onboarding == "configured" and ((.enrolled | not) or .session == "")) then
  "offer"
else
  "skip"
end
