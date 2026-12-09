// Package price turns a response's usage into what it costs, in the
// caller's unit of credit.
//
// A Rate holds the per-million-unit prices of one model: uncached input,
// output, cache reads and cache writes by lifetime class, the long rates
// that apply past a prompt-length threshold, and optional priority-serving
// rates. Rate.Prices applies a Usage's adjustments to a Rate (long prompt,
// priority serving, a regional option) and Cost turns the adjusted Prices
// and the Usage into an amount, adding a price per call.
//
// A Table looks a model up by its id, or by the longest table id that
// prefixes it at a "-" separator. A model no entry matches is priced at the
// caller's floor raised to the highest known rate in every category, so a
// missing entry can only overstate a cost, never understate it.
//
// The package ships no prices. Rates, the floor, the multiples and the price
// per call are the caller's data, as is how its model ids are normalized.
package price
