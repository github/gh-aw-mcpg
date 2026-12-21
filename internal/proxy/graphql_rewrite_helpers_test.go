package proxy

func InjectGuardFields(body []byte, toolName string) []byte {
	out, err := injectGuardFields(body, toolName, &graphQLParseCache{})
	if err != nil {
		panic(err)
	}
	return out
}
