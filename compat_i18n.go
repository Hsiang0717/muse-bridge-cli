package main

import "muse/internal/i18n"

// Temporary strangler bridge delegating root package i18n helpers to
// muse/internal/i18n until all callers migrate.

type tuiLocale = i18n.Locale

var (
	tuiLangOrder = i18n.LangOrder
	tuiLocales   = i18n.Locales
	enBySource   = i18n.EnBySource
)

func normalizeLangCode(code string) (string, bool) { return i18n.NormalizeLangCode(code) }
func currentLang() string                          { return i18n.CurrentLang() }
func applyLang(code string) bool                   { return i18n.ApplyLang(code) }
func initLangFromConfig()                          { i18n.InitFromConfig(loadConfig().Lang) }
func langUsageText() string                        { return i18n.UsageText() }
func tr(key string) string                         { return i18n.T(key) }
func trf(key string, args ...any) string           { return i18n.Tf(key, args...) }
func trDesc(s string) string                       { return i18n.Desc(s) }
func trCategory(cat string) string                 { return i18n.Category(cat) }
