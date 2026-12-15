package host

var CreateDigest = createDigest

func InputDigest(conversation, mode, text string) string {
	return digest(CommandInput, conversation, mode, text)
}

var ResidentCreateDigest = residentCreateDigest
