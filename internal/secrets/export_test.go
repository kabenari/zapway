package secrets

import "io"

// SetRandForTest replaces the nonce source.
func (c *Cipher) SetRandForTest(r io.Reader) { c.rand = r }
