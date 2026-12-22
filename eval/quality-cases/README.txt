Review quality cases
====================

The .diff files in this directory are evaluation data. Several of them contain
deliberate defects. Do not apply them and do not copy code from them.

Every path in the diffs is under testdata/quality-fixture/. That directory does
not exist in this repository and must not be created.

../quality-cases.yaml lists the cases. The eval gives a reviewer the title, the
description and the diff of a case, and compares the line numbers of its
findings with the regions of the case. The id, kind and note are not shown to
the reviewer.

Kinds:
  planted   the diff contains one defect written for this set
  reverted  the diff brings back code that was fixed earlier in this
            repository, moved into a self-contained file with other names
  control   the corrected version of the case named in pairs_with

Regions give line numbers of the file after the change. On a planted or
reverted case, a finding that overlaps the region counts as a catch (recall).
On a control, the region marks the same code after the correction, and a
finding that overlaps it counts as a false alarm (alarm rate).

A control has the same title and description as its pair. When you change one,
change the other, and check the region line numbers again after editing a diff.
