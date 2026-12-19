package reviewer

const (
	// findingsSeparator marks the boundary before structured findings JSON.
	findingsSeparator = "MRINSPECT-FINDINGS-JSON"

	// singleFindingsContract tells single-review models how to emit structured findings.
	singleFindingsContract = "\n\nAfter the complete markdown review above, append a machine-readable copy of the findings. Output one line containing only the token MRINSPECT-FINDINGS-JSON, then exactly one fenced code block opened with three backticks followed by json and closed with three backticks, and nothing after the closing fence. Write that token line exactly once in your whole reply and never inside a code block. The block must hold one JSON object of the form {\"laneId\":\"single\",\"findings\":[...]}. Each finding has the required string fields \"title\", \"severity\" (one of \"high\", \"medium\", \"low\") and \"rationale\", and the optional fields \"file\" (string), \"line\" and \"endLine\" (integers), \"category\" and \"suggestion\" (strings). List the findings in the same order as the rows of the Findings table, one finding per row. If the review has no findings, use an empty array."
)
