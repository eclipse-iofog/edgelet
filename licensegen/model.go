package main

import "github.com/Datasance/license-gen/sbom"

type (
	Component = sbom.Component
	Hash      = sbom.Hash
	Prop      = sbom.Prop
)

const (
	scopeRequired = sbom.ScopeRequired
	scopeOptional = sbom.ScopeOptional
	scopeExcluded = sbom.ScopeExcluded

	relDepends  = sbom.RelDepends
	relContains = sbom.RelContains
	relTest     = sbom.RelTest
	relExcluded = sbom.RelExcluded

	propPrefix = "edgelet:"
)

func prop(name, value string) Prop { return sbom.P(name, value) }

func sortComponents(comps []Component) { sbom.Sort(comps) }

func detectLicense(text string) string { return sbom.DetectLicense(text) }

func readLicenseText(dir string) (string, error) { return sbom.ReadLicenseText(dir) }

func normalizeNewlines(s string) string { return sbom.NormalizeNewlines(s) }

func uniqueStrings(in []string) []string { return sbom.UniqueStrings(in) }
