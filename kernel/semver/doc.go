// Package semver parses semantic versions and matches them against version
// requirements written the way Cargo writes them.
//
// A version follows Semantic Versioning 2.0.0 strictly: three numbers, an
// optional pre-release and optional build metadata, with no leading "v", no
// leading zeros and no spaces. Build metadata never affects precedence.
//
// A requirement is a comma-separated list of comparators that must all hold.
// A comparator without an operator is a caret comparator, so "1.2" means
// "^1.2". Caret allows changes that keep the left-most nonzero number, tilde
// allows patch changes, and a wildcard or a missing number leaves that part
// free:
//
//	^1.2.3  >=1.2.3, <2.0.0
//	^0.2.3  >=0.2.3, <0.3.0
//	^0.0.3  =0.0.3
//	^1.2    >=1.2.0, <2.0.0
//	^0.0    >=0.0.0, <0.1.0
//	^1      >=1.0.0, <2.0.0
//	~1.2.3  >=1.2.3, <1.3.0
//	~1      >=1.0.0, <2.0.0
//	1.*     >=1.0.0, <2.0.0
//	>1.2    >=1.3.0
//	*       any release
//
// A pre-release version matches a requirement only when one of its
// comparators names a pre-release of the same major.minor.patch. ^0.1.0 does
// not match 0.1.0-alpha.3, while ^0.1.0-alpha.1 does. Ranges written for
// releases therefore never pick up a pre-release by accident.
package semver
