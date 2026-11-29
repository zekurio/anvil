// Package marker owns how anvil recognizes a file it wrote itself: the
// processed tag it sets on the video stream of every output, and the content
// sample the publish journal records for every published file, which still
// identifies it after a rename, a hardlink, or a copy that dropped the tag.
package marker
