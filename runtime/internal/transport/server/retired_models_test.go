package server

func retiredApp(appID, module, model string) string {
	return "schema_version: 1\n" +
		"app:\n" +
		"  app_id: " + appID + "\n" +
		"  name: Retired\n" +
		"  version: \"0.1.0\"\n" +
		"tools:\n" +
		"  modules:\n" +
		"    " + module + ":\n" +
		"agents:\n" +
		"  - id: main\n" +
		"    role: worker\n" +
		"    brain: { provider: openai, backend: openai_compat, model: " + model + ", config: { api_key: placeholder } }\n" +
		"    system_prompt: hi\n" +
		"  - id: helper\n" +
		"    role: worker\n" +
		"    brain:\n" +
		"      provider: openai\n" +
		"      backend: openai_compat\n" +
		"      model: \"" + model + "\"\n" +
		"      config:\n" +
		"        api_key: placeholder\n" +
		"    system_prompt: \"keep " + model + "-pro in this text\"\n"
}
