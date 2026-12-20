package routes

import "fmt"

func modelNotFoundError(model string) map[string]any {
	return map[string]any{
		"message": fmt.Sprintf("The model '%s' does not exist on this gateway. GET /v1/models lists the available models.", model),
		"type":    "invalid_request_error",
		"code":    "model_not_provided_by_tide",
		"param":   "model",
	}
}

func planRestrictionError(model string) map[string]any {
	return map[string]any{
		"message": fmt.Sprintf("Your plan does not include the model '%s'.", model),
		"type":    "permission_error",
		"code":    "plan_restriction_no_credential",
		"param":   "model",
	}
}
