// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

// pdfText extracts the text of a PDF document.
func pdfText(body []byte) ([]Text, error) {
	return nil, &SkipError{ReasonUnsupported} // not yet
}
