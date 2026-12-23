//go:build race

package archive

// raceOn：带竞态检查编译时，每次申请内存都会多出一些，量出来的不准。
const raceOn = true
