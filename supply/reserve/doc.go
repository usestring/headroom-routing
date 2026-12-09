// Package reserve decides how much of an account is kept back, and when that
// kept capacity may be borrowed.
//
// A protected account belongs to someone who also uses it directly, so it
// keeps a share of each window. Three states lend from it:
//
//   - lose-it: as the long window nears its reset, quota its owner is not
//     forecast to need would expire unused, so the account may be used down
//     to max(tier floor, owner need + margin, own floor);
//   - buffer: when no other account can serve without a refusal, the account
//     serves down to the caller class's floor, within that class's request
//     and token caps per activation, then rests;
//   - none: the account keeps its reserve.
//
// While the owner is using the account now, lose-it lends less of it in
// proportion to the risk the owner runs short, and never stops lending. An
// account whose spent window would be billed as overage leaves the candidates
// unless the caller allows a daily number of billed requests.
//
// Status: types only. See docs/design/go-consolidation.md.
package reserve
