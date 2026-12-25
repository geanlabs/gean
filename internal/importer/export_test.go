package importer

import transition "github.com/geanlabs/gean/internal/transition/izar"

// SetVerifier sets what checks the signatures from now on.
func (i *Importer) SetVerifier(verify transition.SignatureVerifier) { i.verify = newVerifier(verify) }
