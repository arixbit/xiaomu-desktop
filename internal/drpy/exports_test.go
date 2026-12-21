package drpy

import "testing"

func TestClassAssetSelection(t *testing.T) {
	host := map[string]string{"catvod": ""}
	for _, tc := range []struct {
		name, script   string
		fallback, want bool
	}{
		{"host Spider", `import { Spider } from 'catvod'; class Base extends Spider {} export default class Demo extends Base {}`, true, false},
		{"aliased Spider", `import { Spider as S } from 'catvod'; class A extends S {} class B extends A {} export default class Demo extends B {}`, true, false},
		{"split static methods", `class A {static init(){}} class B extends A {static home(){}} export default class Demo extends B {}`, false, true},
		{"external Spider", `import {Spider} from './other.js'; class Base extends Spider {} export default class Demo extends Base {}`, true, true},
		{"cycle", `class A extends B {} class B extends A {} export default class Demo extends B {}`, true, true},
		{"unknown base", `class A extends factory() {} export default class Demo extends A {}`, false, false},
	} {
		if got := usesDrpyAssets(tc.script, tc.fallback, host); got != tc.want {
			t.Errorf("%s: usesDrpyAssets = %t, want %t", tc.name, got, tc.want)
		}
	}
}
