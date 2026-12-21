package config

// applyDefaults fills in the fields the declaration surface gives a default
// semantics to. It runs after decoding and before fingerprinting, so equivalent
// documents that spell a default out and documents that omit it normalize onto
// the same declaration. A file whose kind is omitted plays the prompt role.
// Values written in the source are never overwritten and no other field is given
// a value the source did not name.
func applyDefaults(d *Declaration) {
	for i := range d.Agents {
		a := &d.Agents[i]
		for j := range a.Files {
			if a.Files[j].Kind == "" {
				a.Files[j].Kind = defaultFileKind
			}
		}
	}
}

// defaultFileKind is the file kind a file ref takes when its kind is omitted.
const defaultFileKind = FileKindPrompt
