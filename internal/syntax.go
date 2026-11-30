// Copyright (c) 2026, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package internal

// SetPrinterVariant configures a *syntax.Printer with a syntax.LangVariant.
// The syntax package installs this hook for shfmt without exposing a printer
// option or creating an import cycle.
var SetPrinterVariant func(printer any, variant int)
