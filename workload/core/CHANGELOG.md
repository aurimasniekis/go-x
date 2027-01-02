# Changelog

## [0.2.0](https://github.com/aurimasniekis/go-x/compare/workload/core/v0.1.0...workload/core/v0.2.0) (2027-01-02)


### ⚠ BREAKING CHANGES

* **workload/core:** `workload.Gateway` holds a slice now, so it can no longer be compared with `==` or used as a map key. Compare the fields you need (`slices.Equal` for `Ports`), or use `reflect.DeepEqual`.

### Features

* **workload/core:** add workloads without a network, extra gateway ports and followed logs ([#727](https://github.com/aurimasniekis/go-x/issues/727)) ([0c3e3a5](https://github.com/aurimasniekis/go-x/commit/0c3e3a51ba729838d3a794e45c5247f00b5ed66e))

## 0.1.0 (2027-01-02)


### Features

* **workload/core:** add workload/core module ([#697](https://github.com/aurimasniekis/go-x/issues/697)) ([291cba2](https://github.com/aurimasniekis/go-x/commit/291cba285b2a4a21fb98a1ac4c2fad91623eebe5))
