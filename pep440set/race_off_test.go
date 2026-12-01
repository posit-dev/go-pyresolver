// SPDX-License-Identifier: Apache-2.0 OR MIT

//go:build !race

package pep440set

// raceEnabled lets a timing check skip under the race detector.
const raceEnabled = false
