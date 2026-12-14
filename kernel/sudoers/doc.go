// Package sudoers writes rules of sudoers for the user to install, and reads
// what sudo says of the rules there are. It never changes sudoers.
//
// A rule without a password is worth root to whoever can make it run
// something else than was meant, so a command that sudoers cannot name
// exactly, or whose program the user can change, gets no rule.
package sudoers
