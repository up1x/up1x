// Package daemon runs the local kernel: one process per workspace per
// user, which alone opens the store of the workspace, and which every
// command reaches through a unix socket.
//
// A kernel holds an exclusive lock file in the store folder, so a store
// never has two kernels. It listens on a socket in a private folder of the
// user and writes the discovery file kernel.json, with the socket, its PID
// and its version, in the store folder. Clients find the kernel through the
// store, never by computing the socket path from their own environment,
// and start it when it is not running. A kernel stops on its own once no
// client is connected and no Run keeps it alive for the idle limit.
//
// The environment of the kernel is not the one of the command that
// started it: the command passes on only the variables that locate the
// user's folders and those that env.allow in the user's configuration
// names, and the kernel records the PATH of the user's login shell.
package daemon
