// Package probe is the least relay that answers the questions of project/adr/0010-verification.md §4: it lets
// servers join, records exactly what they send, and delivers what a test tells it to, in the form the test
// chooses. It decides nothing by itself.
//
// It is a test instrument, not the beginning of the relay: it keeps everything in memory, retries nothing, and
// reaches private addresses.
package probe
