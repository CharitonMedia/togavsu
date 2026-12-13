package modulekit

import _ "embed"

// CardCaptureJS defines window.TogavsuCard.collect for opaque module pages.
// Serve these bytes as text/javascript, or use /payments/module-card.js.
// See docs/modules/CARD-CAPTURE.md for the capability and message contract.
//
//go:embed card.js
var CardCaptureJS []byte
