package query

import "slices"

// PlaceLanguages is the column order of the embedded photo gazetteer.
var PlaceLanguages = []string{"en", "ar", "bn", "de", "el", "es", "fa", "fr", "he", "hi", "hu", "id", "it", "ja", "ko", "nl", "pl", "pt", "ru", "sv", "tr", "uk", "ur", "vi", "zh", "zht"}

func PlaceLanguageIndex(code string) int {
	return slices.Index(PlaceLanguages, code)
}
